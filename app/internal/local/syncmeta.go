package local

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"togo/shared"
)

const (
	dirtyClean = 0
	dirtyPush  = 1
	dirtyAdopt = 2
)

// OutboxTask is a local edit waiting to be pushed, plus the edit sequence
// the ack must match before the row is marked clean.
type OutboxTask struct {
	Task    shared.Task
	EditSeq int64
}

// OutboxMemory is a local memory edit waiting to be pushed.
type OutboxMemory struct {
	Memory  shared.Memory
	EditSeq int64
}

type rowMeta struct {
	base    int64
	fields  []string
	editSeq int64
	dirty   int
	found   bool
}

func (d *DB) backfillSyncMeta() error {
	raw, err := json.Marshal(shared.TaskFields())
	if err != nil {
		return err
	}
	if _, err := d.db.Exec(`UPDATE tasks SET fields = ? WHERE dirty = 1 AND fields = '' AND rev = 0`, string(raw)); err != nil {
		return err
	}
	mem, err := json.Marshal(shared.MemoryFields())
	if err != nil {
		return err
	}
	_, err = d.db.Exec(`UPDATE memories SET fields = ? WHERE dirty = 1 AND fields = '' AND rev = 0`, string(mem))
	return err
}

func (d *DB) taskMeta(ctx context.Context, id string) (rowMeta, error) {
	var meta rowMeta
	var fields string
	err := d.db.QueryRowContext(ctx, `SELECT base_rev, fields, edit_seq, dirty FROM tasks WHERE id = ?`, id).Scan(&meta.base, &fields, &meta.editSeq, &meta.dirty)
	if errors.Is(err, sql.ErrNoRows) {
		return rowMeta{}, nil
	}
	if err != nil {
		return rowMeta{}, err
	}
	meta.found = true
	meta.fields = decodeFields(fields)
	return meta, nil
}

func (d *DB) memoryMeta(ctx context.Context, id string) (rowMeta, error) {
	var meta rowMeta
	var fields string
	err := d.db.QueryRowContext(ctx, `SELECT base_rev, fields, edit_seq, dirty FROM memories WHERE id = ?`, id).Scan(&meta.base, &fields, &meta.editSeq, &meta.dirty)
	if errors.Is(err, sql.ErrNoRows) {
		return rowMeta{}, nil
	}
	if err != nil {
		return rowMeta{}, err
	}
	meta.found = true
	meta.fields = decodeFields(fields)
	return meta, nil
}

func (d *DB) putTaskEdit(ctx context.Context, t shared.Task) error {
	meta, err := d.taskMeta(ctx, t.ID)
	if err != nil {
		return err
	}
	var fields []string
	base := int64(0)
	seq := int64(1)
	rev := int64(0)
	if meta.found {
		prev, err := d.Task(ctx, t.ID)
		if err != nil {
			return err
		}
		changed := shared.ChangedTaskFields(prev, t)
		rev = prev.Rev
		seq = meta.editSeq + 1
		if meta.dirty == dirtyPush {
			fields = unionFields(meta.fields, changed)
			base = meta.base
		} else {
			fields = changed
			base = prev.Rev
		}
		if len(changed) == 0 && meta.dirty != dirtyPush {
			return nil
		}
		if !prev.CreatedAt.IsZero() {
			t.CreatedAt = prev.CreatedAt
		}
	}
	t.Rev = rev
	return d.writeTask(ctx, t, base, fields, seq, dirtyPush)
}

func (d *DB) putTaskClean(ctx context.Context, incoming shared.Task) error {
	incoming.BaseRev = 0
	incoming.Fields = nil
	meta, err := d.taskMeta(ctx, incoming.ID)
	if err != nil {
		return err
	}
	if !meta.found {
		return d.writeTask(ctx, incoming, incoming.Rev, nil, 0, dirtyClean)
	}
	local, err := d.Task(ctx, incoming.ID)
	if err != nil {
		return err
	}
	if meta.dirty == dirtyPush && local.Rev == 0 && meta.base == 0 && len(meta.fields) == 0 {
		// An offline create has not been accepted yet. Keep it; the push
		// will insert it or learn that the id already exists.
		return nil
	}
	if meta.dirty == dirtyAdopt || meta.dirty == dirtyClean {
		if meta.dirty == dirtyClean && incoming.Rev != 0 && incoming.Rev < local.Rev {
			return nil
		}
		return d.writeTask(ctx, incoming, incoming.Rev, nil, meta.editSeq, dirtyClean)
	}
	if incoming.Deleted() && !local.Deleted() && !containsField(meta.fields, shared.FieldDeleted) {
		return d.writeTask(ctx, incoming, incoming.Rev, nil, meta.editSeq, dirtyClean)
	}
	if local.Deleted() && incoming.Deleted() {
		return d.writeTask(ctx, incoming, incoming.Rev, nil, meta.editSeq, dirtyClean)
	}
	merged := incoming
	var keep []string
	for _, field := range meta.fields {
		if taskFieldEqual(field, local, incoming) {
			continue
		}
		shared.ApplyTaskFields(&merged, local, []string{field})
		keep = append(keep, field)
	}
	if len(keep) == 0 {
		return d.writeTask(ctx, incoming, incoming.Rev, nil, meta.editSeq, dirtyClean)
	}
	merged.Rev = incoming.Rev
	return d.writeTask(ctx, merged, incoming.Rev, keep, meta.editSeq, dirtyPush)
}

func (d *DB) putMemoryEdit(ctx context.Context, m shared.Memory) error {
	meta, err := d.memoryMeta(ctx, m.ID)
	if err != nil {
		return err
	}
	var fields []string
	base := int64(0)
	seq := int64(1)
	rev := int64(0)
	if meta.found {
		prev, err := d.Memory(ctx, m.ID)
		if err != nil {
			return err
		}
		changed := shared.ChangedMemoryFields(prev, m)
		rev = prev.Rev
		seq = meta.editSeq + 1
		if meta.dirty == dirtyPush {
			fields = unionFields(meta.fields, changed)
			base = meta.base
		} else {
			fields = changed
			base = prev.Rev
		}
		if len(changed) == 0 && meta.dirty != dirtyPush {
			return nil
		}
		if !prev.CreatedAt.IsZero() {
			m.CreatedAt = prev.CreatedAt
		}
	}
	m.Rev = rev
	return d.writeMemory(ctx, m, base, fields, seq, dirtyPush)
}

func (d *DB) putMemoryClean(ctx context.Context, incoming shared.Memory) error {
	incoming.BaseRev = 0
	incoming.Fields = nil
	meta, err := d.memoryMeta(ctx, incoming.ID)
	if err != nil {
		return err
	}
	if !meta.found {
		return d.writeMemory(ctx, incoming, incoming.Rev, nil, 0, dirtyClean)
	}
	local, err := d.Memory(ctx, incoming.ID)
	if err != nil {
		return err
	}
	if meta.dirty == dirtyAdopt || meta.dirty == dirtyClean {
		if meta.dirty == dirtyClean && incoming.Rev != 0 && incoming.Rev < local.Rev {
			return nil
		}
		return d.writeMemory(ctx, incoming, incoming.Rev, nil, meta.editSeq, dirtyClean)
	}
	if incoming.Deleted() && !local.Deleted() && !containsField(meta.fields, shared.FieldDeleted) {
		return d.writeMemory(ctx, incoming, incoming.Rev, nil, meta.editSeq, dirtyClean)
	}
	if local.Deleted() && incoming.Deleted() {
		return d.writeMemory(ctx, incoming, incoming.Rev, nil, meta.editSeq, dirtyClean)
	}
	merged := incoming
	var keep []string
	for _, field := range meta.fields {
		if memoryFieldEqual(field, local, incoming) {
			continue
		}
		shared.ApplyMemoryFields(&merged, local, []string{field})
		keep = append(keep, field)
	}
	if len(keep) == 0 {
		return d.writeMemory(ctx, incoming, incoming.Rev, nil, meta.editSeq, dirtyClean)
	}
	merged.Rev = incoming.Rev
	return d.writeMemory(ctx, merged, incoming.Rev, keep, meta.editSeq, dirtyPush)
}

// OutboxTasks returns dirty tasks with the base revision and field list the
// push sends.
func (d *DB) OutboxTasks(ctx context.Context, limit int) ([]OutboxTask, error) {
	rows, err := d.db.QueryContext(ctx, taskSelect+`, base_rev, fields, edit_seq FROM tasks WHERE dirty = ? ORDER BY updated_at LIMIT ?`, dirtyPush, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OutboxTask
	for rows.Next() {
		t, base, fields, seq, err := scanTaskOutboxRow(rows)
		if err != nil {
			return nil, err
		}
		t.BaseRev = base
		t.Fields = fields
		out = append(out, OutboxTask{Task: t, EditSeq: seq})
	}
	return out, rows.Err()
}

// OutboxMemories returns dirty memories ready to push.
func (d *DB) OutboxMemories(ctx context.Context, limit int) ([]OutboxMemory, error) {
	rows, err := d.db.QueryContext(ctx, memorySelect+`, base_rev, fields, edit_seq FROM memories WHERE dirty = ? ORDER BY updated_at LIMIT ?`, dirtyPush, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OutboxMemory
	for rows.Next() {
		m, base, fields, seq, err := scanMemoryOutboxRow(rows)
		if err != nil {
			return nil, err
		}
		m.BaseRev = base
		m.Fields = fields
		out = append(out, OutboxMemory{Memory: m, EditSeq: seq})
	}
	return out, rows.Err()
}

// TaskAck is the server's answer for one pushed task.
type TaskAck struct {
	ID      string
	Rev     int64
	EditSeq int64
	Applied bool
	Merged  bool
	Task    *shared.Task
}

// MemoryAck is the server's answer for one pushed memory.
type MemoryAck struct {
	ID      string
	Rev     int64
	EditSeq int64
	Applied bool
	Merged  bool
	Memory  *shared.Memory
}

// AckTask records a push result. A merged row is replaced with the server's
// copy when the user has not edited it again; edits made during the push are
// rebased onto that copy.
func (d *DB) AckTask(ctx context.Context, ack TaskAck) error {
	meta, err := d.taskMeta(ctx, ack.ID)
	if err != nil || !meta.found {
		return err
	}
	current, err := d.Task(ctx, ack.ID)
	if err != nil {
		return err
	}
	if !ack.Applied {
		if meta.editSeq != ack.EditSeq {
			return d.keepNewerTask(ctx, current, meta, ack.EditSeq)
		}
		_, err = d.db.ExecContext(ctx, `UPDATE tasks SET dirty = ? WHERE id = ?`, dirtyAdopt, ack.ID)
		return err
	}
	if ack.Merged && ack.Task != nil {
		base := *ack.Task
		base.BaseRev = 0
		base.Fields = nil
		if meta.editSeq == ack.EditSeq {
			return d.writeTask(ctx, base, base.Rev, nil, meta.editSeq, dirtyClean)
		}
		// Edits that landed while the push was in flight are replayed onto the
		// server's merged row. The field list is everything still dirty.
		changed := fieldsSince(meta.fields, ack.EditSeq, meta.editSeq)
		shared.ApplyTaskFields(&base, current, changed)
		if len(changed) == 0 {
			return d.writeTask(ctx, base, base.Rev, nil, meta.editSeq, dirtyClean)
		}
		return d.writeTask(ctx, base, base.Rev, changed, meta.editSeq, dirtyPush)
	}
	if meta.editSeq == ack.EditSeq {
		_, err = d.db.ExecContext(ctx, `UPDATE tasks SET rev = ?, base_rev = ?, fields = '', dirty = ? WHERE id = ?`, ack.Rev, ack.Rev, dirtyClean, ack.ID)
		return err
	}
	return d.keepNewerTask(ctx, current, meta, ack.EditSeq)
}

// AckMemory records a push result for a memory.
func (d *DB) AckMemory(ctx context.Context, ack MemoryAck) error {
	meta, err := d.memoryMeta(ctx, ack.ID)
	if err != nil || !meta.found {
		return err
	}
	current, err := d.Memory(ctx, ack.ID)
	if err != nil {
		return err
	}
	if !ack.Applied {
		if meta.editSeq != ack.EditSeq {
			return nil
		}
		_, err = d.db.ExecContext(ctx, `UPDATE memories SET dirty = ? WHERE id = ?`, dirtyAdopt, ack.ID)
		return err
	}
	if ack.Merged && ack.Memory != nil {
		base := *ack.Memory
		base.BaseRev = 0
		base.Fields = nil
		if meta.editSeq == ack.EditSeq {
			return d.writeMemory(ctx, base, base.Rev, nil, meta.editSeq, dirtyClean)
		}
		changed := meta.fields
		shared.ApplyMemoryFields(&base, current, changed)
		if len(changed) == 0 {
			return d.writeMemory(ctx, base, base.Rev, nil, meta.editSeq, dirtyClean)
		}
		return d.writeMemory(ctx, base, base.Rev, changed, meta.editSeq, dirtyPush)
	}
	if meta.editSeq == ack.EditSeq {
		_, err = d.db.ExecContext(ctx, `UPDATE memories SET rev = ?, base_rev = ?, fields = '', dirty = ? WHERE id = ?`, ack.Rev, ack.Rev, dirtyClean, ack.ID)
		return err
	}
	_, err = d.db.ExecContext(ctx, `UPDATE memories SET rev = ?, base_rev = ? WHERE id = ?`, ack.Rev, ack.Rev, ack.ID)
	return err
}

func (d *DB) keepNewerTask(ctx context.Context, current shared.Task, meta rowMeta, pushedSeq int64) error {
	if meta.editSeq == pushedSeq {
		_, err := d.db.ExecContext(ctx, `UPDATE tasks SET dirty = ? WHERE id = ?`, dirtyAdopt, current.ID)
		return err
	}
	// Edits landed after the push. Keep the recorded field list; the next
	// pull rebases them onto the server row by base revision.
	_, err := d.db.ExecContext(ctx, `UPDATE tasks SET dirty = ? WHERE id = ?`, dirtyPush, current.ID)
	return err
}

func (d *DB) writeTask(ctx context.Context, t shared.Task, base int64, fields []string, seq int64, dirty int) error {
	t.BaseRev = 0
	t.Fields = nil
	_, err := d.db.ExecContext(ctx, `
INSERT INTO tasks (id, title, notes, status, priority, due_at, remind_at, remind_repeat, tags, list, done_at, source, created_at, updated_at, deleted_at, rev, base_rev, fields, edit_seq, dirty)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	title = excluded.title, notes = excluded.notes, status = excluded.status,
	priority = excluded.priority, due_at = excluded.due_at, remind_at = excluded.remind_at,
	remind_repeat = excluded.remind_repeat,
	tags = excluded.tags, list = excluded.list, done_at = excluded.done_at, source = excluded.source,
	created_at = excluded.created_at, updated_at = excluded.updated_at, deleted_at = excluded.deleted_at,
	rev = excluded.rev, base_rev = excluded.base_rev, fields = excluded.fields, edit_seq = excluded.edit_seq, dirty = excluded.dirty`,
		t.ID, t.Title, t.Notes, string(t.Status), int(t.Priority), millis(t.DueAt), millis(t.RemindAt), t.RemindRepeat,
		joinTags(t.Tags), t.List, millis(t.DoneAt), t.Source, millis(t.CreatedAt), millis(t.UpdatedAt), millis(t.DeletedAt),
		t.Rev, base, encodeFields(fields), seq, dirty)
	return err
}

func (d *DB) writeMemory(ctx context.Context, m shared.Memory, base int64, fields []string, seq int64, dirty int) error {
	m.BaseRev = 0
	m.Fields = nil
	_, err := d.db.ExecContext(ctx, `
INSERT INTO memories (id, kind, text, tags, pinned, created_at, updated_at, deleted_at, rev, base_rev, fields, edit_seq, dirty)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
	kind = excluded.kind, text = excluded.text, tags = excluded.tags, pinned = excluded.pinned,
	created_at = excluded.created_at, updated_at = excluded.updated_at, deleted_at = excluded.deleted_at,
	rev = excluded.rev, base_rev = excluded.base_rev, fields = excluded.fields, edit_seq = excluded.edit_seq, dirty = excluded.dirty`,
		m.ID, string(m.Kind), m.Text, joinTags(m.Tags), boolInt(m.Pinned), millis(m.CreatedAt), millis(m.UpdatedAt), millis(m.DeletedAt),
		m.Rev, base, encodeFields(fields), seq, dirty)
	return err
}

func scanTaskOutboxRow(row scanner) (shared.Task, int64, []string, int64, error) {
	var t shared.Task
	var status, tags string
	var priority int
	var due, remind, done, created, updated, deleted, rev, base, seq int64
	var fields string
	err := row.Scan(&t.ID, &t.Title, &t.Notes, &status, &priority, &due, &remind, &t.RemindRepeat, &tags, &t.List,
		&done, &t.Source, &created, &updated, &deleted, &rev, &base, &fields, &seq)
	if err != nil {
		return shared.Task{}, 0, nil, 0, err
	}
	t.Status = shared.Status(status)
	t.Priority = shared.Priority(priority)
	t.DueAt = fromMillis(due)
	t.RemindAt = fromMillis(remind)
	t.DoneAt = fromMillis(done)
	t.CreatedAt = fromMillis(created)
	t.UpdatedAt = fromMillis(updated)
	t.DeletedAt = fromMillis(deleted)
	t.Rev = rev
	if tags != "" {
		t.Tags = splitTags(tags)
	}
	return t, base, decodeFields(fields), seq, nil
}

func scanMemoryOutboxRow(row scanner) (shared.Memory, int64, []string, int64, error) {
	var m shared.Memory
	var kind, tags, fields string
	var pinned int
	var created, updated, deleted, rev, base, seq int64
	err := row.Scan(&m.ID, &kind, &m.Text, &tags, &pinned, &created, &updated, &deleted, &rev, &base, &fields, &seq)
	if err != nil {
		return shared.Memory{}, 0, nil, 0, err
	}
	m.Kind = shared.MemoryKind(kind)
	m.Pinned = pinned != 0
	m.CreatedAt = fromMillis(created)
	m.UpdatedAt = fromMillis(updated)
	m.DeletedAt = fromMillis(deleted)
	m.Rev = rev
	if tags != "" {
		m.Tags = splitTags(tags)
	}
	return m, base, decodeFields(fields), seq, nil
}

func splitTags(tags string) []string {
	return decodeList(tags)
}

func joinTags(tags []string) string {
	if len(tags) == 0 {
		return ""
	}
	out := tags[0]
	for _, tag := range tags[1:] {
		out += "\x1f" + tag
	}
	return out
}

func decodeList(tags string) []string {
	if tags == "" {
		return nil
	}
	var out []string
	start := 0
	for i := 0; i < len(tags); i++ {
		if tags[i] == '\x1f' {
			if i > start {
				out = append(out, tags[start:i])
			}
			start = i + 1
		}
	}
	if start < len(tags) {
		out = append(out, tags[start:])
	}
	return out
}

func encodeFields(fields []string) string {
	if len(fields) == 0 {
		return ""
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return ""
	}
	return string(raw)
}

func decodeFields(raw string) []string {
	if raw == "" {
		return nil
	}
	var fields []string
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		return nil
	}
	return fields
}

func unionFields(a, b []string) []string {
	seen := map[string]struct{}{}
	var out []string
	for _, field := range a {
		if _, ok := seen[field]; ok {
			continue
		}
		seen[field] = struct{}{}
		out = append(out, field)
	}
	for _, field := range b {
		if _, ok := seen[field]; ok {
			continue
		}
		seen[field] = struct{}{}
		out = append(out, field)
	}
	return out
}

func containsField(fields []string, want string) bool {
	for _, field := range fields {
		if field == want {
			return true
		}
	}
	return false
}

func taskFieldEqual(field string, a, b shared.Task) bool {
	probe := a
	shared.ApplyTaskFields(&probe, b, []string{field})
	return len(shared.ChangedTaskFields(a, probe)) == 0
}

func memoryFieldEqual(field string, a, b shared.Memory) bool {
	probe := a
	shared.ApplyMemoryFields(&probe, b, []string{field})
	return len(shared.ChangedMemoryFields(a, probe)) == 0
}

func fieldsSince(fields []string, pushed, current int64) []string {
	if current == pushed {
		return nil
	}
	return fields
}
