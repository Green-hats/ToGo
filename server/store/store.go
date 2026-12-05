// Package store is the cloud's persistence: an SQLite database, through the
// modernc.org/sqlite driver, which is pure Go and so needs no cgo to build or
// to cross-compile.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite" // the pure-Go SQLite driver

	"togo/shared"
)

// ErrNoRows is what a lookup returns when nothing matches.
var ErrNoRows = sql.ErrNoRows

// Store owns the database.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

// Open opens the database at path, creating it and its schema. The special
// path ":memory:" makes a private in-memory database, which tests use.
func Open(path string) (*Store, error) {
	dsn := path
	if path == ":memory:" {
		// An in-memory database lives as long as its connection; a pool that
		// opens a second one would find it empty.
		dsn = "file::memory:?cache=shared"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// SQLite writes one thing at a time; more connections only contend.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA journal_mode = WAL; PRAGMA foreign_keys = ON; PRAGMA busy_timeout = 5000;`); err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{db: db, now: func() time.Time { return time.Now().UTC() }}
	if err := s.migrate(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// SetClock replaces the store's clock, which tests use to make times exact.
func (s *Store) SetClock(now func() time.Time) { s.now = now }

// Now is the store's clock, in UTC.
func (s *Store) Now() time.Time { return s.now().UTC() }

func (s *Store) migrate(ctx context.Context) error {
	const schema = `
CREATE TABLE IF NOT EXISTS users (
	id           TEXT PRIMARY KEY,
	email        TEXT NOT NULL UNIQUE COLLATE NOCASE,
	name         TEXT NOT NULL DEFAULT '',
	password_hash TEXT NOT NULL,
	created_at   INTEGER NOT NULL,
	tz           TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS tokens (
	hash       TEXT PRIMARY KEY,
	user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	device     TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	last_used  INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS tokens_user ON tokens(user_id);

CREATE TABLE IF NOT EXISTS tasks (
	user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	id         TEXT NOT NULL,
	title      TEXT NOT NULL,
	notes      TEXT NOT NULL DEFAULT '',
	status     TEXT NOT NULL DEFAULT 'open',
	priority   INTEGER NOT NULL DEFAULT 0,
	due_at     INTEGER NOT NULL DEFAULT 0,
	remind_at  INTEGER NOT NULL DEFAULT 0,
	remind_repeat TEXT NOT NULL DEFAULT '',
	remind_resume_at INTEGER NOT NULL DEFAULT 0,
	tags       TEXT NOT NULL DEFAULT '',
	list       TEXT NOT NULL DEFAULT '',
	done_at    INTEGER NOT NULL DEFAULT 0,
	source     TEXT NOT NULL DEFAULT 'manual',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	deleted_at INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (user_id, id)
);
CREATE INDEX IF NOT EXISTS tasks_updated ON tasks(user_id, updated_at);
CREATE INDEX IF NOT EXISTS tasks_remind ON tasks(remind_at) WHERE remind_at > 0 AND deleted_at = 0;

CREATE TABLE IF NOT EXISTS memories (
	user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	id         TEXT NOT NULL,
	kind       TEXT NOT NULL DEFAULT 'fact',
	text       TEXT NOT NULL,
	tags       TEXT NOT NULL DEFAULT '',
	pinned     INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	deleted_at INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (user_id, id)
);
CREATE INDEX IF NOT EXISTS memories_updated ON memories(user_id, updated_at);

CREATE TABLE IF NOT EXISTS usage (
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	day     TEXT NOT NULL,
	kind    TEXT NOT NULL,
	n       INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (user_id, day, kind)
);

CREATE TABLE IF NOT EXISTS meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS telegram_links (
	user_id    TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
	chat_id    INTEGER NOT NULL UNIQUE,
	username   TEXT NOT NULL DEFAULT '',
	linked_at  INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS telegram_codes (
	code       TEXT PRIMARY KEY,
	user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	expires_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS telegram_pending (
	chat_id    INTEGER PRIMARY KEY,
	user_id    TEXT NOT NULL,
	action     TEXT NOT NULL,
	task_id    TEXT NOT NULL,
	expires_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS telegram_updates (
	update_id INTEGER PRIMARY KEY,
	seen_at   INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS reminder_fires (
	user_id    TEXT NOT NULL,
	task_id    TEXT NOT NULL,
	occurrence INTEGER NOT NULL,
	sent       INTEGER NOT NULL DEFAULT 0,
	fired_at   INTEGER NOT NULL,
	PRIMARY KEY (user_id, task_id, occurrence)
);
`
	if _, err := s.db.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("store: migrate: %w", err)
	}
	// Databases created before reminders shipped need the new columns.
	// A fresh database already has them, and adding twice is not an error
	// we surface: the column check skips that.
	alters := []struct{ table, column, decl string }{
		{"users", "tz", "TEXT NOT NULL DEFAULT ''"},
		{"tasks", "remind_repeat", "TEXT NOT NULL DEFAULT ''"},
		{"tasks", "remind_resume_at", "INTEGER NOT NULL DEFAULT 0"},
	}
	for _, alt := range alters {
		if err := s.addColumn(ctx, alt.table, alt.column, alt.decl); err != nil {
			return err
		}
	}
	return nil
}

// addColumn adds a column when an older database does not have it yet.
func (s *Store) addColumn(ctx context.Context, table, column, decl string) error {
	rows, err := s.db.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return fmt.Errorf("store: migrate %s: %w", table, err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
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
	_, err = s.db.ExecContext(ctx, `ALTER TABLE `+table+` ADD COLUMN `+column+` `+decl)
	if err != nil {
		return fmt.Errorf("store: add %s.%s: %w", table, column, err)
	}
	return nil
}

// millis converts a time to the integer milliseconds the schema stores, and
// back; a zero time is 0.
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

// ---- Users ----

// User is an account row, with its password hash kept out of the API's types.
type User struct {
	ID           string
	Email        string
	Name         string
	PasswordHash string
	CreatedAt    time.Time
}

// Account converts the user to the wire type.
func (u User) Account() shared.Account {
	return shared.Account{ID: u.ID, Email: u.Email, Name: u.Name, CreatedAt: u.CreatedAt}
}

// CreateUser stores a user.
func (s *Store) CreateUser(ctx context.Context, u User) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO users (id, email, name, password_hash, created_at) VALUES (?, ?, ?, ?, ?)`,
		u.ID, strings.ToLower(strings.TrimSpace(u.Email)), u.Name, u.PasswordHash, millis(u.CreatedAt))
	return err
}

// UserByEmail finds a user by email, ignoring case.
func (s *Store) UserByEmail(ctx context.Context, email string) (User, error) {
	return s.scanUser(s.db.QueryRowContext(ctx,
		`SELECT id, email, name, password_hash, created_at FROM users WHERE email = ?`,
		strings.ToLower(strings.TrimSpace(email))))
}

// UserByID finds a user by identifier.
func (s *Store) UserByID(ctx context.Context, id string) (User, error) {
	return s.scanUser(s.db.QueryRowContext(ctx,
		`SELECT id, email, name, password_hash, created_at FROM users WHERE id = ?`, id))
}

// CountUsers reports how many accounts exist, which the server uses to let the
// first account be created without a token.
func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n)
	return n, err
}

func (s *Store) scanUser(row *sql.Row) (User, error) {
	var u User
	var created int64
	if err := row.Scan(&u.ID, &u.Email, &u.Name, &u.PasswordHash, &created); err != nil {
		return User{}, err
	}
	u.CreatedAt = fromMillis(created)
	return u, nil
}

// ---- Tokens ----

// Token is a stored bearer token, kept by its hash.
type Token struct {
	Hash     string
	UserID   string
	Device   string
	Created  time.Time
	LastUsed time.Time
}

// CreateToken stores a token.
func (s *Store) CreateToken(ctx context.Context, t Token) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO tokens (hash, user_id, device, created_at, last_used) VALUES (?, ?, ?, ?, ?)`,
		t.Hash, t.UserID, t.Device, millis(t.Created), millis(t.LastUsed))
	return err
}

// TokenUser looks a token up and returns the user behind it, touching the
// token's last-used time.
func (s *Store) TokenUser(ctx context.Context, hash string) (User, error) {
	var userID string
	err := s.db.QueryRowContext(ctx, `SELECT user_id FROM tokens WHERE hash = ?`, hash).Scan(&userID)
	if err != nil {
		return User{}, err
	}
	_, _ = s.db.ExecContext(ctx, `UPDATE tokens SET last_used = ? WHERE hash = ?`, millis(s.Now()), hash)
	return s.UserByID(ctx, userID)
}

// DeleteToken forgets a token, which signs one device out.
func (s *Store) DeleteToken(ctx context.Context, hash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM tokens WHERE hash = ?`, hash)
	return err
}

// DeleteUserTokens forgets every token of a user but keep, which a password
// change does.
func (s *Store) DeleteUserTokens(ctx context.Context, userID, keep string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM tokens WHERE user_id = ? AND hash <> ?`, userID, keep)
	return err
}

// ---- Tasks ----

// UpsertTask stores a task if it is newer than the stored one. stored reports
// whether the row went in; applied is false when the store already had a newer
// version, which the caller reports as a conflict.
func (s *Store) UpsertTask(ctx context.Context, userID string, t shared.Task) (applied bool, err error) {
	if t.ID == "" {
		return false, errors.New("store: task has no id")
	}
	res, err := s.db.ExecContext(ctx, `
INSERT INTO tasks (user_id, id, title, notes, status, priority, due_at, remind_at, remind_repeat, tags, list, done_at, source, created_at, updated_at, deleted_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(user_id, id) DO UPDATE SET
	title = excluded.title, notes = excluded.notes, status = excluded.status,
	priority = excluded.priority, due_at = excluded.due_at, remind_at = excluded.remind_at,
	remind_repeat = excluded.remind_repeat,
	tags = excluded.tags, list = excluded.list, done_at = excluded.done_at, source = excluded.source,
	created_at = excluded.created_at, updated_at = excluded.updated_at, deleted_at = excluded.deleted_at
WHERE excluded.updated_at > tasks.updated_at`,
		userID, t.ID, t.Title, t.Notes, string(t.Status), int(t.Priority), millis(t.DueAt), millis(t.RemindAt), t.RemindRepeat,
		strings.Join(t.Tags, "\x1f"), t.List, millis(t.DoneAt), t.Source, millis(t.CreatedAt), millis(t.UpdatedAt), millis(t.DeletedAt))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// TasksSince returns a user's tasks whose UpdatedAt is at or after since, at
// most limit rows. A zero since returns everything from the beginning.
func (s *Store) TasksSince(ctx context.Context, userID string, since time.Time, limit int) ([]shared.Task, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, title, notes, status, priority, due_at, remind_at, remind_repeat, tags, list, done_at, source, created_at, updated_at, deleted_at
FROM tasks WHERE user_id = ? AND updated_at >= ?
ORDER BY updated_at, id LIMIT ?`, userID, millis(since), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []shared.Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// TaskByID returns one task, tombstones included.
func (s *Store) TaskByID(ctx context.Context, userID, id string) (shared.Task, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT id, title, notes, status, priority, due_at, remind_at, remind_repeat, tags, list, done_at, source, created_at, updated_at, deleted_at
FROM tasks WHERE user_id = ? AND id = ?`, userID, id)
	return scanTask(row)
}

type scanner interface{ Scan(dest ...any) error }

func scanTask(row scanner) (shared.Task, error) {
	var t shared.Task
	var status, tags, source string
	var priority int
	var due, remind, done, updated, created, deleted int64
	err := row.Scan(&t.ID, &t.Title, &t.Notes, &status, &priority, &due, &remind, &t.RemindRepeat, &tags, &t.List,
		&done, &source, &created, &updated, &deleted)
	if err != nil {
		return shared.Task{}, err
	}
	t.Status = shared.Status(status)
	t.Priority = shared.Priority(priority)
	t.DueAt = fromMillis(due)
	t.RemindAt = fromMillis(remind)
	t.DoneAt = fromMillis(done)
	t.Source = source
	t.CreatedAt = fromMillis(created)
	t.UpdatedAt = fromMillis(updated)
	t.DeletedAt = fromMillis(deleted)
	if tags != "" {
		t.Tags = strings.Split(tags, "\x1f")
	}
	return t, nil
}

// ---- Memories ----

// UpsertMemory stores a memory if it is newer than the stored one.
func (s *Store) UpsertMemory(ctx context.Context, userID string, m shared.Memory) (applied bool, err error) {
	if m.ID == "" {
		return false, errors.New("store: memory has no id")
	}
	res, err := s.db.ExecContext(ctx, `
INSERT INTO memories (user_id, id, kind, text, tags, pinned, created_at, updated_at, deleted_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(user_id, id) DO UPDATE SET
	kind = excluded.kind, text = excluded.text, tags = excluded.tags, pinned = excluded.pinned,
	created_at = excluded.created_at, updated_at = excluded.updated_at, deleted_at = excluded.deleted_at
WHERE excluded.updated_at > memories.updated_at`,
		userID, m.ID, string(m.Kind), m.Text, strings.Join(m.Tags, "\x1f"), boolInt(m.Pinned),
		millis(m.CreatedAt), millis(m.UpdatedAt), millis(m.DeletedAt))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// MemoriesSince returns a user's memories whose UpdatedAt is at or after since.
func (s *Store) MemoriesSince(ctx context.Context, userID string, since time.Time, limit int) ([]shared.Memory, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, kind, text, tags, pinned, created_at, updated_at, deleted_at
FROM memories WHERE user_id = ? AND updated_at >= ?
ORDER BY updated_at, id LIMIT ?`, userID, millis(since), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []shared.Memory
	for rows.Next() {
		m, err := scanMemory(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func scanMemory(row scanner) (shared.Memory, error) {
	var m shared.Memory
	var kind, tags string
	var pinned int
	var created, updated, deleted int64
	if err := row.Scan(&m.ID, &kind, &m.Text, &tags, &pinned, &created, &updated, &deleted); err != nil {
		return shared.Memory{}, err
	}
	m.Kind = shared.MemoryKind(kind)
	m.Pinned = pinned != 0
	m.CreatedAt = fromMillis(created)
	m.UpdatedAt = fromMillis(updated)
	m.DeletedAt = fromMillis(deleted)
	if tags != "" {
		m.Tags = strings.Split(tags, "\x1f")
	}
	return m, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ---- Usage, which caps what a user may spend on the AI ----

// BumpUsage counts one use of kind for the user on the given day (UTC,
// "2006-01-02"), and returns the new count.
func (s *Store) BumpUsage(ctx context.Context, userID, day, kind string) (int, error) {
	if _, err := s.db.ExecContext(ctx, `
INSERT INTO usage (user_id, day, kind, n) VALUES (?, ?, ?, 1)
ON CONFLICT(user_id, day, kind) DO UPDATE SET n = n + 1`, userID, day, kind); err != nil {
		return 0, err
	}
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT n FROM usage WHERE user_id = ? AND day = ? AND kind = ?`,
		userID, day, kind).Scan(&n)
	return n, err
}

// Usage reports the count of kind for the user on the day.
func (s *Store) Usage(ctx context.Context, userID, day, kind string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT n FROM usage WHERE user_id = ? AND day = ? AND kind = ?`,
		userID, day, kind).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return n, err
}
