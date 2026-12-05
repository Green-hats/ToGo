// Package local is the app's own storage: one SQLite file under the user data
// directory, holding the tasks, the memories, and the cursor the sync engine
// resumes from.
//
// The database is pure Go (modernc.org/sqlite), as the server's is, so the app
// still builds without cgo. Every write stamps a row with the time it changed,
// which is what the sync engine compares and what the cloud stores as the
// row's version.
package local

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"togo/shared"
)

// DB owns the file.
type DB struct {
	db  *sql.DB
	now func() time.Time
}

// Open opens or creates the database at path.
func Open(path string) (*DB, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA journal_mode = WAL; PRAGMA busy_timeout = 5000; PRAGMA foreign_keys = ON;`); err != nil {
		db.Close()
		return nil, err
	}
	d := &DB{db: db, now: func() time.Time { return time.Now().UTC() }}
	if err := d.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return d, nil
}

// Close closes the database.
func (d *DB) Close() error { return d.db.Close() }

// Now is the store's clock.
func (d *DB) Now() time.Time { return d.now().UTC() }

// SetClock replaces the clock, which tests use.
func (d *DB) SetClock(now func() time.Time) { d.now = now }

func (d *DB) migrate() error {
	const schema = `
CREATE TABLE IF NOT EXISTS tasks (
	id         TEXT PRIMARY KEY,
	title      TEXT NOT NULL,
	notes      TEXT NOT NULL DEFAULT '',
	status     TEXT NOT NULL DEFAULT 'open',
	priority   INTEGER NOT NULL DEFAULT 0,
	due_at     INTEGER NOT NULL DEFAULT 0,
	remind_at  INTEGER NOT NULL DEFAULT 0,
	remind_repeat TEXT NOT NULL DEFAULT '',
	tags       TEXT NOT NULL DEFAULT '',
	list       TEXT NOT NULL DEFAULT '',
	done_at    INTEGER NOT NULL DEFAULT 0,
	source     TEXT NOT NULL DEFAULT 'manual',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	deleted_at INTEGER NOT NULL DEFAULT 0,
	dirty      INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS tasks_dirty ON tasks(dirty);
CREATE INDEX IF NOT EXISTS tasks_updated ON tasks(updated_at);

CREATE TABLE IF NOT EXISTS memories (
	id         TEXT PRIMARY KEY,
	kind       TEXT NOT NULL DEFAULT 'fact',
	text       TEXT NOT NULL,
	tags       TEXT NOT NULL DEFAULT '',
	pinned     INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	deleted_at INTEGER NOT NULL DEFAULT 0,
	dirty      INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS memories_dirty ON memories(dirty);

CREATE TABLE IF NOT EXISTS meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS outbox (
	id      INTEGER PRIMARY KEY AUTOINCREMENT,
	kind    TEXT NOT NULL,
	row_id  TEXT NOT NULL,
	at      INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS reminder_seen (
	task_id    TEXT NOT NULL,
	occurrence INTEGER NOT NULL,
	PRIMARY KEY (task_id, occurrence)
);
`
	if _, err := d.db.Exec(schema); err != nil {
		return err
	}
	if err := d.addColumn("tasks", "remind_repeat", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	return nil
}

// addColumn adds a column when an older database does not have it yet.
func (d *DB) addColumn(table, column, decl string) error {
	rows, err := d.db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notNull, pk int
		var name, typ string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return err
		}
		if name == column {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = d.db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + column + ` ` + decl)
	return err
}

// ---- Metadata: the cursor, the account, and anything else small ----

// Get reads a metadata value, or "" when it was never set.
func (d *DB) Get(key string) (string, error) {
	var v string
	err := d.db.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// Set writes a metadata value.
func (d *DB) Set(key, value string) error {
	_, err := d.db.Exec(`INSERT INTO meta (key, value) VALUES (?, ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// Delete removes a metadata value.
func (d *DB) Delete(key string) error {
	_, err := d.db.Exec(`DELETE FROM meta WHERE key = ?`, key)
	return err
}

// ---- Tasks ----

func millis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UTC().UnixMilli()
}

func fromMillis(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

// PutTask writes a task as given, marking it as a local change to push. A nil
// time field is stored as the zero time, which JSON omits.
func (d *DB) PutTask(ctx context.Context, t shared.Task) error {
	_, err := d.db.ExecContext(ctx, `
INSERT INTO tasks (id, title, notes, status, priority, due_at, remind_at, remind_repeat, tags, list, done_at, source, created_at, updated_at, deleted_at, dirty)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1)
ON CONFLICT(id) DO UPDATE SET
	title = excluded.title, notes = excluded.notes, status = excluded.status,
	priority = excluded.priority, due_at = excluded.due_at, remind_at = excluded.remind_at,
	remind_repeat = excluded.remind_repeat,
	tags = excluded.tags, list = excluded.list, done_at = excluded.done_at, source = excluded.source,
	created_at = excluded.created_at, updated_at = excluded.updated_at, deleted_at = excluded.deleted_at,
	dirty = 1`,
		t.ID, t.Title, t.Notes, string(t.Status), int(t.Priority), millis(t.DueAt), millis(t.RemindAt), t.RemindRepeat,
		strings.Join(t.Tags, "\x1f"), t.List, millis(t.DoneAt), t.Source,
		millis(t.CreatedAt), millis(t.UpdatedAt), millis(t.DeletedAt))
	return err
}

// PutCleanTask stores a task from the cloud without marking it dirty: it is the
// cloud's version, not a local change.
func (d *DB) PutCleanTask(ctx context.Context, t shared.Task) error {
	_, err := d.db.ExecContext(ctx, `
INSERT INTO tasks (id, title, notes, status, priority, due_at, remind_at, remind_repeat, tags, list, done_at, source, created_at, updated_at, deleted_at, dirty)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)
ON CONFLICT(id) DO UPDATE SET
	title = excluded.title, notes = excluded.notes, status = excluded.status,
	priority = excluded.priority, due_at = excluded.due_at, remind_at = excluded.remind_at,
	remind_repeat = excluded.remind_repeat,
	tags = excluded.tags, list = excluded.list, done_at = excluded.done_at, source = excluded.source,
	created_at = excluded.created_at, updated_at = excluded.updated_at, deleted_at = excluded.deleted_at,
	dirty = 0
WHERE excluded.updated_at >= tasks.updated_at`,
		t.ID, t.Title, t.Notes, string(t.Status), int(t.Priority), millis(t.DueAt), millis(t.RemindAt), t.RemindRepeat,
		strings.Join(t.Tags, "\x1f"), t.List, millis(t.DoneAt), t.Source,
		millis(t.CreatedAt), millis(t.UpdatedAt), millis(t.DeletedAt))
	return err
}

// Task reads one task by id.
func (d *DB) Task(ctx context.Context, id string) (shared.Task, error) {
	return scanTask(d.db.QueryRowContext(ctx, taskColumns+` WHERE id = ?`, id))
}

// Tasks returns every task, tombstones left out, in the order the board shows
// them: by status, then by due time, then by creation.
func (d *DB) Tasks(ctx context.Context) ([]shared.Task, error) {
	return d.queryTasks(ctx, taskColumns+` WHERE deleted_at = 0 ORDER BY
		CASE status WHEN 'doing' THEN 0 WHEN 'open' THEN 1 WHEN 'done' THEN 2 ELSE 3 END,
		CASE WHEN due_at = 0 THEN 1 ELSE 0 END, due_at, created_at`)
}

// DirtyTasks returns the tasks changed since the last successful push.
func (d *DB) DirtyTasks(ctx context.Context, limit int) ([]shared.Task, error) {
	return d.queryTasks(ctx, taskColumns+` WHERE dirty = 1 ORDER BY updated_at LIMIT ?`, limit)
}

// MarkTasksClean clears the dirty flags of tasks the cloud accepted.
func (d *DB) MarkTasksClean(ctx context.Context, ids []string, updatedAt time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	// Only clear the flag of the version that was pushed: a local edit made
	// while the push was in flight must stay dirty.
	query := `UPDATE tasks SET dirty = 0 WHERE id IN (` + placeholders(len(ids)) + `) AND updated_at <= ?`
	args := make([]any, 0, len(ids)+1)
	for _, id := range ids {
		args = append(args, id)
	}
	args = append(args, millis(updatedAt))
	_, err := d.db.ExecContext(ctx, query, args...)
	return err
}

// TasksSince returns the tasks the app changed at or after since, tombstones
// included, which the cloud endpoint on the phone serves.
func (d *DB) TasksSince(ctx context.Context, since time.Time, limit int) ([]shared.Task, error) {
	return d.queryTasks(ctx, taskColumns+` WHERE updated_at >= ? ORDER BY updated_at, id LIMIT ?`, millis(since), limit)
}

const taskColumns = `SELECT id, title, notes, status, priority, due_at, remind_at, remind_repeat, tags, list, done_at, source, created_at, updated_at, deleted_at FROM tasks`

func (d *DB) queryTasks(ctx context.Context, query string, args ...any) ([]shared.Task, error) {
	rows, err := d.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []shared.Task{}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

type scanner interface{ Scan(dest ...any) error }

func scanTask(row scanner) (shared.Task, error) {
	var t shared.Task
	var status, tags string
	var priority int
	var due, remind, done, created, updated, deleted int64
	err := row.Scan(&t.ID, &t.Title, &t.Notes, &status, &priority, &due, &remind, &t.RemindRepeat, &tags, &t.List,
		&done, &t.Source, &created, &updated, &deleted)
	if err != nil {
		return shared.Task{}, err
	}
	t.Status = shared.Status(status)
	t.Priority = shared.Priority(priority)
	t.DueAt = fromMillis(due)
	t.RemindAt = fromMillis(remind)
	t.DoneAt = fromMillis(done)
	t.CreatedAt = fromMillis(created)
	t.UpdatedAt = fromMillis(updated)
	t.DeletedAt = fromMillis(deleted)
	if tags != "" {
		t.Tags = strings.Split(tags, "\x1f")
	}
	return t, nil
}

// CountTasks reports how many live tasks there are.
func (d *DB) CountTasks(ctx context.Context) (int, error) {
	var n int
	err := d.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE deleted_at = 0`).Scan(&n)
	return n, err
}

// Lists returns the distinct lists in use, sorted.
func (d *DB) Lists(ctx context.Context) ([]string, error) {
	return d.distinctColumn(ctx, `SELECT DISTINCT list FROM tasks WHERE deleted_at = 0 AND list <> '' ORDER BY list`)
}

// Tags returns the distinct tags in use, sorted.
func (d *DB) Tags(ctx context.Context) ([]string, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT tags FROM tasks WHERE deleted_at = 0 AND tags <> ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	seen := map[string]struct{}{}
	out := []string{}
	for rows.Next() {
		var joined string
		if err := rows.Scan(&joined); err != nil {
			return nil, err
		}
		for _, tag := range strings.Split(joined, "\x1f") {
			if tag == "" {
				continue
			}
			if _, ok := seen[tag]; ok {
				continue
			}
			seen[tag] = struct{}{}
			out = append(out, tag)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sortStrings(out)
	return out, nil
}

func (d *DB) distinctColumn(ctx context.Context, query string) ([]string, error) {
	rows, err := d.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// ---- Memories ----

// PutMemory writes a memory as given, marking it to push.
func (d *DB) PutMemory(ctx context.Context, m shared.Memory) error {
	_, err := d.db.ExecContext(ctx, `
INSERT INTO memories (id, kind, text, tags, pinned, created_at, updated_at, deleted_at, dirty)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1)
ON CONFLICT(id) DO UPDATE SET
	kind = excluded.kind, text = excluded.text, tags = excluded.tags, pinned = excluded.pinned,
	created_at = excluded.created_at, updated_at = excluded.updated_at, deleted_at = excluded.deleted_at,
	dirty = 1`,
		m.ID, string(m.Kind), m.Text, strings.Join(m.Tags, "\x1f"), boolInt(m.Pinned),
		millis(m.CreatedAt), millis(m.UpdatedAt), millis(m.DeletedAt))
	return err
}

// PutCleanMemory stores a memory from the cloud.
func (d *DB) PutCleanMemory(ctx context.Context, m shared.Memory) error {
	_, err := d.db.ExecContext(ctx, `
INSERT INTO memories (id, kind, text, tags, pinned, created_at, updated_at, deleted_at, dirty)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0)
ON CONFLICT(id) DO UPDATE SET
	kind = excluded.kind, text = excluded.text, tags = excluded.tags, pinned = excluded.pinned,
	created_at = excluded.created_at, updated_at = excluded.updated_at, deleted_at = excluded.deleted_at,
	dirty = 0
WHERE excluded.updated_at >= memories.updated_at`,
		m.ID, string(m.Kind), m.Text, strings.Join(m.Tags, "\x1f"), boolInt(m.Pinned),
		millis(m.CreatedAt), millis(m.UpdatedAt), millis(m.DeletedAt))
	return err
}

// Memory reads one memory by id, tombstones included.
func (d *DB) Memory(ctx context.Context, id string) (shared.Memory, error) {
	rows, err := d.queryMemories(ctx, memoryColumns+` WHERE id = ?`, id)
	if err != nil {
		return shared.Memory{}, err
	}
	if len(rows) == 0 {
		return shared.Memory{}, ErrNoMemory
	}
	return rows[0], nil
}

// Memories returns every live memory, pinned first, then newest.
func (d *DB) Memories(ctx context.Context) ([]shared.Memory, error) {
	return d.queryMemories(ctx, memoryColumns+` WHERE deleted_at = 0 ORDER BY pinned DESC, updated_at DESC`)
}

// DirtyMemories returns the memories to push.
func (d *DB) DirtyMemories(ctx context.Context, limit int) ([]shared.Memory, error) {
	return d.queryMemories(ctx, memoryColumns+` WHERE dirty = 1 ORDER BY updated_at LIMIT ?`, limit)
}

// MemoriesSince returns the memories changed at or after since.
func (d *DB) MemoriesSince(ctx context.Context, since time.Time, limit int) ([]shared.Memory, error) {
	return d.queryMemories(ctx, memoryColumns+` WHERE updated_at >= ? ORDER BY updated_at, id LIMIT ?`, millis(since), limit)
}

// MarkMemoriesClean clears the dirty flags of memories the cloud accepted.
func (d *DB) MarkMemoriesClean(ctx context.Context, ids []string, updatedAt time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	query := `UPDATE memories SET dirty = 0 WHERE id IN (` + placeholders(len(ids)) + `) AND updated_at <= ?`
	args := make([]any, 0, len(ids)+1)
	for _, id := range ids {
		args = append(args, id)
	}
	args = append(args, millis(updatedAt))
	_, err := d.db.ExecContext(ctx, query, args...)
	return err
}

const memoryColumns = `SELECT id, kind, text, tags, pinned, created_at, updated_at, deleted_at FROM memories`

func (d *DB) queryMemories(ctx context.Context, query string, args ...any) ([]shared.Memory, error) {
	rows, err := d.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []shared.Memory{}
	for rows.Next() {
		var m shared.Memory
		var kind, tags string
		var pinned int
		var created, updated, deleted int64
		if err := rows.Scan(&m.ID, &kind, &m.Text, &tags, &pinned, &created, &updated, &deleted); err != nil {
			return nil, err
		}
		m.Kind = shared.MemoryKind(kind)
		m.Pinned = pinned != 0
		m.Tags = nil
		if tags != "" {
			m.Tags = strings.Split(tags, "\x1f")
		}
		m.CreatedAt = fromMillis(created)
		m.UpdatedAt = fromMillis(updated)
		m.DeletedAt = fromMillis(deleted)
		out = append(out, m)
	}
	return out, rows.Err()
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// ReminderSeen reports whether this occurrence was already announced on this
// device. The key is the reminder's millisecond time, so the next repeat,
// which carries a new time, is announced again.
func (d *DB) ReminderSeen(ctx context.Context, taskID string, occurrence int64) (bool, error) {
	var n int
	err := d.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM reminder_seen WHERE task_id = ? AND occurrence = ?`, taskID, occurrence).Scan(&n)
	return n > 0, err
}

// MarkReminderSeen records an occurrence so a restart does not announce it again.
func (d *DB) MarkReminderSeen(ctx context.Context, taskID string, occurrence int64) error {
	_, err := d.db.ExecContext(ctx, `INSERT INTO reminder_seen (task_id, occurrence) VALUES (?, ?)
ON CONFLICT(task_id, occurrence) DO NOTHING`, taskID, occurrence)
	return err
}

// ErrNoTask is what Task returns when nothing matches.
var ErrNoTask = fmt.Errorf("local: no such task")

// ErrNoMemory is what Memory returns when nothing matches.
var ErrNoMemory = fmt.Errorf("local: no such memory")
