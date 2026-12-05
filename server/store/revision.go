package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"togo/shared"
)

// WriteTask stores a task the server itself changed. fields empty replaces
// the whole row. Otherwise only those fields move, and only their clocks,
// so a later client push can still merge the fields the server did not touch.
func (s *Store) WriteTask(ctx context.Context, userID string, t shared.Task, fields []string) (shared.Task, error) {
	t.Fields = append([]string(nil), fields...)
	stored, _, _, err := s.withTaskTx(ctx, userID, t, true)
	return stored, err
}

// ApplyClientTask stores a push. applied is false when the base revision was
// stale and nothing could be merged. merged is true when the stored row is
// not the client's whole row. The returned task is what the client should
// adopt, including when the push was refused.
func (s *Store) ApplyClientTask(ctx context.Context, userID string, t shared.Task) (stored shared.Task, applied, merged bool, err error) {
	return s.withTaskTx(ctx, userID, t, false)
}

// WriteMemory stores a memory the server itself changed.
func (s *Store) WriteMemory(ctx context.Context, userID string, m shared.Memory, fields []string) (shared.Memory, error) {
	m.Fields = append([]string(nil), fields...)
	stored, _, _, err := s.withMemoryTx(ctx, userID, m, true)
	return stored, err
}

// ApplyClientMemory stores a pushed memory.
func (s *Store) ApplyClientMemory(ctx context.Context, userID string, m shared.Memory) (stored shared.Memory, applied, merged bool, err error) {
	return s.withMemoryTx(ctx, userID, m, false)
}

// ChangesSince returns tasks and memories with a revision greater than since,
// together ordered by revision, at most limit rows. cursor is the last
// revision included, or since when the page is empty.
func (s *Store) ChangesSince(ctx context.Context, userID string, since int64, limit int) (tasks []shared.Task, memories []shared.Memory, more bool, cursor int64, err error) {
	if limit <= 0 {
		limit = 100
	}
	tasks, err = s.tasksAfter(ctx, userID, since, limit+1)
	if err != nil {
		return nil, nil, false, since, err
	}
	memories, err = s.memoriesAfter(ctx, userID, since, limit+1)
	if err != nil {
		return nil, nil, false, since, err
	}
	type item struct {
		rev    int64
		task   *shared.Task
		memory *shared.Memory
	}
	merged := make([]item, 0, len(tasks)+len(memories))
	for i := range tasks {
		merged = append(merged, item{rev: tasks[i].Rev, task: &tasks[i]})
	}
	for i := range memories {
		merged = append(merged, item{rev: memories[i].Rev, memory: &memories[i]})
	}
	for i := 1; i < len(merged); i++ {
		for j := i; j > 0 && merged[j].rev < merged[j-1].rev; j-- {
			merged[j], merged[j-1] = merged[j-1], merged[j]
		}
	}
	if len(merged) > limit {
		more = true
		merged = merged[:limit]
	}
	cursor = since
	outTasks := []shared.Task{}
	outMemories := []shared.Memory{}
	for _, it := range merged {
		if it.task != nil {
			outTasks = append(outTasks, *it.task)
		}
		if it.memory != nil {
			outMemories = append(outMemories, *it.memory)
		}
		if it.rev > cursor {
			cursor = it.rev
		}
	}
	return outTasks, outMemories, more, cursor, nil
}

func (s *Store) tasksAfter(ctx context.Context, userID string, since int64, limit int) ([]shared.Task, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, title, notes, status, priority, due_at, remind_at, remind_repeat, tags, list, done_at, source, created_at, updated_at, deleted_at, rev
FROM tasks WHERE user_id = ? AND rev > ?
ORDER BY rev, id LIMIT ?`, userID, since, limit)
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

func (s *Store) memoriesAfter(ctx context.Context, userID string, since int64, limit int) ([]shared.Memory, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, kind, text, tags, pinned, created_at, updated_at, deleted_at, rev
FROM memories WHERE user_id = ? AND rev > ?
ORDER BY rev, id LIMIT ?`, userID, since, limit)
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

func (s *Store) withTaskTx(ctx context.Context, userID string, incoming shared.Task, server bool) (shared.Task, bool, bool, error) {
	if incoming.ID == "" {
		return shared.Task{}, false, false, errors.New("store: task has no id")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return shared.Task{}, false, false, err
	}
	defer tx.Rollback()
	stored, applied, merged, err := s.applyTaskTx(ctx, tx, userID, incoming, server)
	if err != nil {
		return shared.Task{}, false, false, err
	}
	if err := tx.Commit(); err != nil {
		return shared.Task{}, false, false, err
	}
	return stored, applied, merged, nil
}

func (s *Store) withMemoryTx(ctx context.Context, userID string, incoming shared.Memory, server bool) (shared.Memory, bool, bool, error) {
	if incoming.ID == "" {
		return shared.Memory{}, false, false, errors.New("store: memory has no id")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return shared.Memory{}, false, false, err
	}
	defer tx.Rollback()
	stored, applied, merged, err := s.applyMemoryTx(ctx, tx, userID, incoming, server)
	if err != nil {
		return shared.Memory{}, false, false, err
	}
	if err := tx.Commit(); err != nil {
		return shared.Memory{}, false, false, err
	}
	return stored, applied, merged, nil
}

func (s *Store) applyTaskTx(ctx context.Context, tx *sql.Tx, userID string, incoming shared.Task, server bool) (shared.Task, bool, bool, error) {
	incoming.Normalize()
	current, clocks, found, err := loadTaskTx(ctx, tx, userID, incoming.ID)
	if err != nil {
		return shared.Task{}, false, false, err
	}
	now := s.Now()
	if !found {
		if !server && incoming.BaseRev != 0 {
			return shared.Task{}, false, false, nil
		}
		rev, err := allocRevTx(ctx, tx, userID)
		if err != nil {
			return shared.Task{}, false, false, err
		}
		incoming.Rev = rev
		incoming.BaseRev = 0
		fields := incoming.Fields
		incoming.Fields = nil
		if incoming.CreatedAt.IsZero() {
			incoming.CreatedAt = now
		}
		incoming.UpdatedAt = bumpTime(now, time.Time{})
		clocks = shared.StampClocks(nil, fields, rev, true)
		if err := saveTaskTx(ctx, tx, userID, incoming, clocks, false); err != nil {
			return shared.Task{}, false, false, err
		}
		return incoming, true, false, nil
	}
	if server {
		next := current
		wrote := append([]string(nil), incoming.Fields...)
		if len(wrote) == 0 {
			shared.CopyTaskContent(&next, incoming)
			next.CreatedAt = current.CreatedAt
			wrote = shared.TaskFields()
		} else {
			shared.ApplyTaskFields(&next, incoming, wrote)
		}
		rev, err := allocRevTx(ctx, tx, userID)
		if err != nil {
			return shared.Task{}, false, false, err
		}
		next.Rev = rev
		next.BaseRev = 0
		next.Fields = nil
		next.UpdatedAt = bumpTime(now, current.UpdatedAt)
		clocks = shared.StampClocks(clocks, wrote, rev, true)
		if err := saveTaskTx(ctx, tx, userID, next, clocks, true); err != nil {
			return shared.Task{}, false, false, err
		}
		return next, true, false, nil
	}
	if incoming.BaseRev == 0 && len(incoming.Fields) == 0 {
		if len(shared.ChangedTaskFields(current, incoming)) == 0 {
			current.BaseRev = 0
			current.Fields = nil
			return current, true, false, nil
		}
		return current, false, false, nil
	}
	outcome := shared.MergeTask(current, incoming, clocks)
	if !outcome.Applied {
		current.BaseRev = 0
		current.Fields = nil
		return current, false, false, nil
	}
	if outcome.Unchanged {
		current.BaseRev = 0
		current.Fields = nil
		return current, true, false, nil
	}
	rev, err := allocRevTx(ctx, tx, userID)
	if err != nil {
		return shared.Task{}, false, false, err
	}
	outcome.Task.Rev = rev
	outcome.Task.BaseRev = 0
	outcome.Task.Fields = nil
	outcome.Task.UpdatedAt = bumpTime(now, current.UpdatedAt)
	if outcome.Task.CreatedAt.IsZero() {
		outcome.Task.CreatedAt = current.CreatedAt
	}
	clocks = shared.StampClocks(clocks, outcome.Wrote, rev, true)
	if err := saveTaskTx(ctx, tx, userID, outcome.Task, clocks, true); err != nil {
		return shared.Task{}, false, false, err
	}
	return outcome.Task, true, outcome.Merged, nil
}

func (s *Store) applyMemoryTx(ctx context.Context, tx *sql.Tx, userID string, incoming shared.Memory, server bool) (shared.Memory, bool, bool, error) {
	incoming.Text = strings.TrimSpace(incoming.Text)
	if incoming.Text == "" && !incoming.Deleted() {
		return shared.Memory{}, false, false, errors.New("store: memory has no text")
	}
	if !incoming.Kind.Valid() {
		incoming.Kind = shared.MemoryFact
	}
	incoming.Tags = shared.NormalizeTags(incoming.Tags)
	current, clocks, found, err := loadMemoryTx(ctx, tx, userID, incoming.ID)
	if err != nil {
		return shared.Memory{}, false, false, err
	}
	now := s.Now()
	if !found {
		if !server && incoming.BaseRev != 0 {
			return shared.Memory{}, false, false, nil
		}
		rev, err := allocRevTx(ctx, tx, userID)
		if err != nil {
			return shared.Memory{}, false, false, err
		}
		incoming.Rev = rev
		incoming.BaseRev = 0
		fields := incoming.Fields
		incoming.Fields = nil
		if incoming.CreatedAt.IsZero() {
			incoming.CreatedAt = now
		}
		incoming.UpdatedAt = bumpTime(now, time.Time{})
		clocks = shared.StampClocks(nil, fields, rev, false)
		if err := saveMemoryTx(ctx, tx, userID, incoming, clocks, false); err != nil {
			return shared.Memory{}, false, false, err
		}
		return incoming, true, false, nil
	}
	if server {
		next := current
		wrote := append([]string(nil), incoming.Fields...)
		if len(wrote) == 0 {
			shared.CopyMemoryContent(&next, incoming)
			next.CreatedAt = current.CreatedAt
			wrote = shared.MemoryFields()
		} else {
			shared.ApplyMemoryFields(&next, incoming, wrote)
		}
		rev, err := allocRevTx(ctx, tx, userID)
		if err != nil {
			return shared.Memory{}, false, false, err
		}
		next.Rev = rev
		next.BaseRev = 0
		next.Fields = nil
		next.UpdatedAt = bumpTime(now, current.UpdatedAt)
		clocks = shared.StampClocks(clocks, wrote, rev, false)
		if err := saveMemoryTx(ctx, tx, userID, next, clocks, true); err != nil {
			return shared.Memory{}, false, false, err
		}
		return next, true, false, nil
	}
	if incoming.BaseRev == 0 && len(incoming.Fields) == 0 {
		if len(shared.ChangedMemoryFields(current, incoming)) == 0 {
			current.BaseRev = 0
			current.Fields = nil
			return current, true, false, nil
		}
		return current, false, false, nil
	}
	outcome := shared.MergeMemory(current, incoming, clocks)
	if !outcome.Applied {
		current.BaseRev = 0
		current.Fields = nil
		return current, false, false, nil
	}
	if outcome.Unchanged {
		current.BaseRev = 0
		current.Fields = nil
		return current, true, false, nil
	}
	rev, err := allocRevTx(ctx, tx, userID)
	if err != nil {
		return shared.Memory{}, false, false, err
	}
	outcome.Memory.Rev = rev
	outcome.Memory.BaseRev = 0
	outcome.Memory.Fields = nil
	outcome.Memory.UpdatedAt = bumpTime(now, current.UpdatedAt)
	if outcome.Memory.CreatedAt.IsZero() {
		outcome.Memory.CreatedAt = current.CreatedAt
	}
	clocks = shared.StampClocks(clocks, outcome.Wrote, rev, false)
	if err := saveMemoryTx(ctx, tx, userID, outcome.Memory, clocks, true); err != nil {
		return shared.Memory{}, false, false, err
	}
	return outcome.Memory, true, outcome.Merged, nil
}

func allocRevTx(ctx context.Context, tx *sql.Tx, userID string) (int64, error) {
	var next int64
	err := tx.QueryRowContext(ctx, `UPDATE users SET next_rev = next_rev + 1 WHERE id = ? RETURNING next_rev`, userID).Scan(&next)
	if err != nil {
		return 0, err
	}
	return next - 1, nil
}

func bumpTime(now, previous time.Time) time.Time {
	now = now.UTC().Truncate(time.Millisecond)
	if previous.IsZero() || now.After(previous) {
		return now
	}
	return previous.Add(time.Millisecond)
}

func loadTaskTx(ctx context.Context, tx *sql.Tx, userID, id string) (shared.Task, shared.FieldClocks, bool, error) {
	row := tx.QueryRowContext(ctx, `
SELECT id, title, notes, status, priority, due_at, remind_at, remind_repeat, tags, list, done_at, source, created_at, updated_at, deleted_at, rev, field_revs
FROM tasks WHERE user_id = ? AND id = ?`, userID, id)
	var t shared.Task
	var status, tags, source, clocks string
	var priority int
	var due, remind, done, created, updated, deleted, rev int64
	err := row.Scan(&t.ID, &t.Title, &t.Notes, &status, &priority, &due, &remind, &t.RemindRepeat, &tags, &t.List,
		&done, &source, &created, &updated, &deleted, &rev, &clocks)
	if errors.Is(err, sql.ErrNoRows) {
		return shared.Task{}, nil, false, nil
	}
	if err != nil {
		return shared.Task{}, nil, false, err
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
	t.Rev = rev
	if tags != "" {
		t.Tags = strings.Split(tags, "\x1f")
	}
	return t, decodeClocks(clocks), true, nil
}

func loadMemoryTx(ctx context.Context, tx *sql.Tx, userID, id string) (shared.Memory, shared.FieldClocks, bool, error) {
	row := tx.QueryRowContext(ctx, `
SELECT id, kind, text, tags, pinned, created_at, updated_at, deleted_at, rev, field_revs
FROM memories WHERE user_id = ? AND id = ?`, userID, id)
	var m shared.Memory
	var kind, tags, clocks string
	var pinned int
	var created, updated, deleted, rev int64
	err := row.Scan(&m.ID, &kind, &m.Text, &tags, &pinned, &created, &updated, &deleted, &rev, &clocks)
	if errors.Is(err, sql.ErrNoRows) {
		return shared.Memory{}, nil, false, nil
	}
	if err != nil {
		return shared.Memory{}, nil, false, err
	}
	m.Kind = shared.MemoryKind(kind)
	m.Pinned = pinned != 0
	m.CreatedAt = fromMillis(created)
	m.UpdatedAt = fromMillis(updated)
	m.DeletedAt = fromMillis(deleted)
	m.Rev = rev
	if tags != "" {
		m.Tags = strings.Split(tags, "\x1f")
	}
	return m, decodeClocks(clocks), true, nil
}

func saveTaskTx(ctx context.Context, tx *sql.Tx, userID string, t shared.Task, clocks shared.FieldClocks, exists bool) error {
	t.BaseRev = 0
	t.Fields = nil
	args := []any{
		t.Title, t.Notes, string(t.Status), int(t.Priority), millis(t.DueAt), millis(t.RemindAt), t.RemindRepeat,
		strings.Join(t.Tags, "\x1f"), t.List, millis(t.DoneAt), t.Source, millis(t.CreatedAt), millis(t.UpdatedAt), millis(t.DeletedAt),
		t.Rev, encodeClocks(clocks),
	}
	if exists {
		args = append(args, userID, t.ID)
		_, err := tx.ExecContext(ctx, `
UPDATE tasks SET title = ?, notes = ?, status = ?, priority = ?, due_at = ?, remind_at = ?, remind_repeat = ?,
	tags = ?, list = ?, done_at = ?, source = ?, created_at = ?, updated_at = ?, deleted_at = ?, rev = ?, field_revs = ?
WHERE user_id = ? AND id = ?`, args...)
		return err
	}
	args = append([]any{userID, t.ID}, args...)
	_, err := tx.ExecContext(ctx, `
INSERT INTO tasks (user_id, id, title, notes, status, priority, due_at, remind_at, remind_repeat, tags, list, done_at, source, created_at, updated_at, deleted_at, rev, field_revs)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, args...)
	return err
}

func saveMemoryTx(ctx context.Context, tx *sql.Tx, userID string, m shared.Memory, clocks shared.FieldClocks, exists bool) error {
	m.BaseRev = 0
	m.Fields = nil
	args := []any{
		string(m.Kind), m.Text, strings.Join(m.Tags, "\x1f"), boolInt(m.Pinned),
		millis(m.CreatedAt), millis(m.UpdatedAt), millis(m.DeletedAt), m.Rev, encodeClocks(clocks),
	}
	if exists {
		args = append(args, userID, m.ID)
		_, err := tx.ExecContext(ctx, `
UPDATE memories SET kind = ?, text = ?, tags = ?, pinned = ?, created_at = ?, updated_at = ?, deleted_at = ?, rev = ?, field_revs = ?
WHERE user_id = ? AND id = ?`, args...)
		return err
	}
	args = append([]any{userID, m.ID}, args...)
	_, err := tx.ExecContext(ctx, `
INSERT INTO memories (user_id, id, kind, text, tags, pinned, created_at, updated_at, deleted_at, rev, field_revs)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, args...)
	return err
}

func encodeClocks(clocks shared.FieldClocks) string {
	if len(clocks) == 0 {
		return ""
	}
	raw, err := json.Marshal(clocks)
	if err != nil {
		return ""
	}
	return string(raw)
}

func decodeClocks(raw string) shared.FieldClocks {
	if strings.TrimSpace(raw) == "" {
		return shared.FieldClocks{}
	}
	var clocks shared.FieldClocks
	if err := json.Unmarshal([]byte(raw), &clocks); err != nil {
		return shared.FieldClocks{}
	}
	return clocks
}

// backfillRevs gives rows from a database that predates revisions a
// monotonic rev, in the order they were last updated. The number is only a
// starting point: later writes append. Field clocks sit at that rev, so a
// client that still has base 0 cannot overwrite them with a whole-row push.
func (s *Store) backfillRevs(ctx context.Context) error {
	type row struct {
		user string
		id   string
		kind string
	}
	var pending []row
	tasks, err := s.db.QueryContext(ctx, `SELECT user_id, id FROM tasks WHERE rev = 0 ORDER BY user_id, updated_at, id`)
	if err != nil {
		return err
	}
	for tasks.Next() {
		var r row
		r.kind = "task"
		if err := tasks.Scan(&r.user, &r.id); err != nil {
			tasks.Close()
			return err
		}
		pending = append(pending, r)
	}
	if err := tasks.Err(); err != nil {
		tasks.Close()
		return err
	}
	tasks.Close()
	memories, err := s.db.QueryContext(ctx, `SELECT user_id, id FROM memories WHERE rev = 0 ORDER BY user_id, updated_at, id`)
	if err != nil {
		return err
	}
	for memories.Next() {
		var r row
		r.kind = "memory"
		if err := memories.Scan(&r.user, &r.id); err != nil {
			memories.Close()
			return err
		}
		pending = append(pending, r)
	}
	if err := memories.Err(); err != nil {
		memories.Close()
		return err
	}
	memories.Close()
	if len(pending) == 0 {
		return nil
	}
	// Tasks and memories were ordered separately. Merge them per user by
	// keeping the query order within each kind, tasks first when the
	// timestamps tie, which is stable enough for a one-time numbering.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	nextByUser := map[string]int64{}
	for _, r := range pending {
		n, ok := nextByUser[r.user]
		if !ok {
			var taskMax, memMax, counter int64
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(rev), 0) FROM tasks WHERE user_id = ?`, r.user).Scan(&taskMax); err != nil {
				return err
			}
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(rev), 0) FROM memories WHERE user_id = ?`, r.user).Scan(&memMax); err != nil {
				return err
			}
			if err := tx.QueryRowContext(ctx, `SELECT next_rev FROM users WHERE id = ?`, r.user).Scan(&counter); err != nil {
				return err
			}
			n = taskMax
			if memMax > n {
				n = memMax
			}
			if counter-1 > n {
				n = counter - 1
			}
		}
		n++
		nextByUser[r.user] = n
		var clocks string
		if r.kind == "task" {
			clocks = encodeClocks(shared.StampClocks(nil, nil, n, true))
			if _, err := tx.ExecContext(ctx, `UPDATE tasks SET rev = ?, field_revs = ? WHERE user_id = ? AND id = ? AND rev = 0`, n, clocks, r.user, r.id); err != nil {
				return err
			}
		} else {
			clocks = encodeClocks(shared.StampClocks(nil, nil, n, false))
			if _, err := tx.ExecContext(ctx, `UPDATE memories SET rev = ?, field_revs = ? WHERE user_id = ? AND id = ? AND rev = 0`, n, clocks, r.user, r.id); err != nil {
				return err
			}
		}
	}
	for user, n := range nextByUser {
		if _, err := tx.ExecContext(ctx, `UPDATE users SET next_rev = ? WHERE id = ? AND next_rev <= ?`, n+1, user, n); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// MoveReminder sets a task's reminder and its server-only resume slot, and
// assigns a new revision so other devices pull the new time. It is what
// snooze and the scheduler's step use.
func (s *Store) MoveReminder(ctx context.Context, userID, taskID string, next, resume time.Time) error {
	task, err := s.TaskByID(ctx, userID, taskID)
	if err != nil {
		return err
	}
	if task.Deleted() {
		return ErrNoRows
	}
	task.RemindAt = next
	if _, err := s.WriteTask(ctx, userID, task, []string{shared.FieldRemindAt}); err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE tasks SET remind_resume_at = ? WHERE user_id = ? AND id = ?`, millis(resume), userID, taskID)
	return err
}
