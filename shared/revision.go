package shared

import "time"

// Field names a push lists in Task.Fields and Memory.Fields. The server
// records the revision at which each field was last written, and a stale
// push may change a field only when the server has not written it since
// BaseRev.
const (
	FieldTitle        = "title"
	FieldNotes        = "notes"
	FieldStatus       = "status"
	FieldPriority     = "priority"
	FieldDueAt        = "dueAt"
	FieldRemindAt     = "remindAt"
	FieldRemindRepeat = "remindRepeat"
	FieldTags         = "tags"
	FieldList         = "list"
	FieldDoneAt       = "doneAt"
	FieldSource       = "source"
	FieldDeleted      = "deleted"

	FieldKind   = "kind"
	FieldText   = "text"
	FieldPinned = "pinned"
)

// TaskFields is every task field a client edit can name.
func TaskFields() []string {
	return []string{
		FieldTitle, FieldNotes, FieldStatus, FieldPriority, FieldDueAt,
		FieldRemindAt, FieldRemindRepeat, FieldTags, FieldList, FieldDoneAt,
		FieldSource, FieldDeleted,
	}
}

// MemoryFields is every memory field a client edit can name.
func MemoryFields() []string {
	return []string{FieldKind, FieldText, FieldTags, FieldPinned, FieldDeleted}
}

// FieldClocks maps a field to the revision that last wrote it.
type FieldClocks map[string]int64

// ChangedTaskFields lists the content fields that differ. Rev, BaseRev,
// Fields and the two timestamps are not content.
func ChangedTaskFields(before, after Task) []string {
	var out []string
	if before.Title != after.Title {
		out = append(out, FieldTitle)
	}
	if before.Notes != after.Notes {
		out = append(out, FieldNotes)
	}
	if before.Status != after.Status {
		out = append(out, FieldStatus)
	}
	if before.Priority != after.Priority {
		out = append(out, FieldPriority)
	}
	if !sameTime(before.DueAt, after.DueAt) {
		out = append(out, FieldDueAt)
	}
	if !sameTime(before.RemindAt, after.RemindAt) {
		out = append(out, FieldRemindAt)
	}
	if before.RemindRepeat != after.RemindRepeat {
		out = append(out, FieldRemindRepeat)
	}
	if !sameTags(before.Tags, after.Tags) {
		out = append(out, FieldTags)
	}
	if before.List != after.List {
		out = append(out, FieldList)
	}
	if !sameTime(before.DoneAt, after.DoneAt) {
		out = append(out, FieldDoneAt)
	}
	if before.Source != after.Source {
		out = append(out, FieldSource)
	}
	if !sameTime(before.DeletedAt, after.DeletedAt) {
		out = append(out, FieldDeleted)
	}
	return out
}

// ChangedMemoryFields lists the content fields that differ.
func ChangedMemoryFields(before, after Memory) []string {
	var out []string
	if before.Kind != after.Kind {
		out = append(out, FieldKind)
	}
	if before.Text != after.Text {
		out = append(out, FieldText)
	}
	if !sameTags(before.Tags, after.Tags) {
		out = append(out, FieldTags)
	}
	if before.Pinned != after.Pinned {
		out = append(out, FieldPinned)
	}
	if !sameTime(before.DeletedAt, after.DeletedAt) {
		out = append(out, FieldDeleted)
	}
	return out
}

// ApplyTaskFields copies fields from src onto dst.
func ApplyTaskFields(dst *Task, src Task, fields []string) {
	for _, field := range fields {
		switch field {
		case FieldTitle:
			dst.Title = src.Title
		case FieldNotes:
			dst.Notes = src.Notes
		case FieldStatus:
			dst.Status = src.Status
		case FieldPriority:
			dst.Priority = src.Priority
		case FieldDueAt:
			dst.DueAt = src.DueAt
		case FieldRemindAt:
			dst.RemindAt = src.RemindAt
		case FieldRemindRepeat:
			dst.RemindRepeat = src.RemindRepeat
		case FieldTags:
			dst.Tags = append([]string(nil), src.Tags...)
		case FieldList:
			dst.List = src.List
		case FieldDoneAt:
			dst.DoneAt = src.DoneAt
		case FieldSource:
			dst.Source = src.Source
		case FieldDeleted:
			dst.DeletedAt = src.DeletedAt
		}
	}
}

// ApplyMemoryFields copies fields from src onto dst.
func ApplyMemoryFields(dst *Memory, src Memory, fields []string) {
	for _, field := range fields {
		switch field {
		case FieldKind:
			dst.Kind = src.Kind
		case FieldText:
			dst.Text = src.Text
		case FieldTags:
			dst.Tags = append([]string(nil), src.Tags...)
		case FieldPinned:
			dst.Pinned = src.Pinned
		case FieldDeleted:
			dst.DeletedAt = src.DeletedAt
		}
	}
}

// CopyTaskContent copies the user-visible fields, not the revision bookkeeping.
func CopyTaskContent(dst *Task, src Task) {
	ApplyTaskFields(dst, src, TaskFields())
	dst.CreatedAt = src.CreatedAt
}

// CopyMemoryContent copies the user-visible fields.
func CopyMemoryContent(dst *Memory, src Memory) {
	ApplyMemoryFields(dst, src, MemoryFields())
	dst.CreatedAt = src.CreatedAt
}

// MergeOutcome is the decision for one pushed row that already exists.
type MergeOutcome struct {
	// Row is the content to store. Rev is not assigned here.
	Task   Task
	Memory Memory
	// Wrote are the fields whose clocks move to the new revision.
	Wrote []string
	// Applied is false when the push must not change the stored row.
	Applied bool
	// Merged is true when the push was based on an older revision and only
	// some of its fields were taken. The client should adopt Row.
	Merged bool
	// Unchanged is true when every field the client sent is already the
	// stored value. The client can drop its dirty flag without a new
	// revision. A retried push after a lost response takes this path.
	Unchanged bool
}

// MergeTask folds a client push into the stored task.
//
// current.Rev is the stored revision. incoming.BaseRev is what the client
// edited. incoming.Fields empty means the whole row. A whole row is stored
// only when the base is current; a stale whole row is refused so a clock
// cannot decide the winner. A stale push with a field list updates each
// field the server has not written since the base. A tombstone the server
// wrote after the base is kept, and a stale push that does not itself
// delete or restore cannot change the row.
func MergeTask(current, incoming Task, clocks FieldClocks) MergeOutcome {
	if incoming.BaseRev > current.Rev {
		return MergeOutcome{Task: current}
	}
	if incoming.BaseRev == current.Rev {
		next := current
		wrote := append([]string(nil), incoming.Fields...)
		if len(wrote) == 0 {
			CopyTaskContent(&next, incoming)
			if next.CreatedAt.IsZero() {
				next.CreatedAt = current.CreatedAt
			}
			wrote = TaskFields()
		} else {
			ApplyTaskFields(&next, incoming, wrote)
		}
		return MergeOutcome{Task: next, Wrote: wrote, Applied: true}
	}
	fields := incoming.Fields
	if len(fields) == 0 {
		return MergeOutcome{Task: current}
	}
	if current.Deleted() && clockOf(clocks, FieldDeleted) > incoming.BaseRev && !containsField(fields, FieldDeleted) {
		return MergeOutcome{Task: current}
	}
	next := current
	var wrote []string
	seen := 0
	matched := 0
	for _, field := range fields {
		if !knownTaskField(field) {
			continue
		}
		seen++
		if taskFieldEqual(field, current, incoming) {
			matched++
			continue
		}
		if clockOf(clocks, field) > incoming.BaseRev {
			continue
		}
		ApplyTaskFields(&next, incoming, []string{field})
		wrote = append(wrote, field)
		matched++
	}
	if len(wrote) == 0 {
		if seen > 0 && matched == seen {
			return MergeOutcome{Task: current, Applied: true, Unchanged: true}
		}
		return MergeOutcome{Task: current}
	}
	return MergeOutcome{Task: next, Wrote: wrote, Applied: true, Merged: true}
}

// MergeMemory folds a client push into the stored memory, by the same rules
// as MergeTask.
func MergeMemory(current, incoming Memory, clocks FieldClocks) MergeOutcome {
	if incoming.BaseRev > current.Rev {
		return MergeOutcome{Memory: current}
	}
	if incoming.BaseRev == current.Rev {
		next := current
		wrote := append([]string(nil), incoming.Fields...)
		if len(wrote) == 0 {
			CopyMemoryContent(&next, incoming)
			if next.CreatedAt.IsZero() {
				next.CreatedAt = current.CreatedAt
			}
			wrote = MemoryFields()
		} else {
			ApplyMemoryFields(&next, incoming, wrote)
		}
		return MergeOutcome{Memory: next, Wrote: wrote, Applied: true}
	}
	fields := incoming.Fields
	if len(fields) == 0 {
		return MergeOutcome{Memory: current}
	}
	if current.Deleted() && clockOf(clocks, FieldDeleted) > incoming.BaseRev && !containsField(fields, FieldDeleted) {
		return MergeOutcome{Memory: current}
	}
	next := current
	var wrote []string
	seen := 0
	matched := 0
	for _, field := range fields {
		if !knownMemoryField(field) {
			continue
		}
		seen++
		if memoryFieldEqual(field, current, incoming) {
			matched++
			continue
		}
		if clockOf(clocks, field) > incoming.BaseRev {
			continue
		}
		ApplyMemoryFields(&next, incoming, []string{field})
		wrote = append(wrote, field)
		matched++
	}
	if len(wrote) == 0 {
		if seen > 0 && matched == seen {
			return MergeOutcome{Memory: current, Applied: true, Unchanged: true}
		}
		return MergeOutcome{Memory: current}
	}
	return MergeOutcome{Memory: next, Wrote: wrote, Applied: true, Merged: true}
}

// StampClocks sets each named field's clock to rev. An empty list stamps
// every task or memory field, which is what a create and a server write of
// the whole row do.
func StampClocks(clocks FieldClocks, fields []string, rev int64, task bool) FieldClocks {
	if clocks == nil {
		clocks = FieldClocks{}
	}
	if len(fields) == 0 {
		if task {
			fields = TaskFields()
		} else {
			fields = MemoryFields()
		}
	}
	for _, field := range fields {
		clocks[field] = rev
	}
	return clocks
}

func clockOf(clocks FieldClocks, field string) int64 {
	if clocks == nil {
		return 0
	}
	return clocks[field]
}

func containsField(fields []string, want string) bool {
	for _, field := range fields {
		if field == want {
			return true
		}
	}
	return false
}

func taskFieldEqual(field string, a, b Task) bool {
	probe := a
	ApplyTaskFields(&probe, b, []string{field})
	return len(ChangedTaskFields(a, probe)) == 0
}

func memoryFieldEqual(field string, a, b Memory) bool {
	probe := a
	ApplyMemoryFields(&probe, b, []string{field})
	return len(ChangedMemoryFields(a, probe)) == 0
}

func knownTaskField(field string) bool {
	return containsField(TaskFields(), field)
}

func knownMemoryField(field string) bool {
	return containsField(MemoryFields(), field)
}

func sameTime(a, b time.Time) bool {
	return normalizeTime(a).Equal(normalizeTime(b))
}

func sameTags(a, b []string) bool {
	aa := NormalizeTags(a)
	bb := NormalizeTags(b)
	if len(aa) != len(bb) {
		return false
	}
	for i := range aa {
		if aa[i] != bb[i] {
			return false
		}
	}
	return true
}
