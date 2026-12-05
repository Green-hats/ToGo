// Package shared holds the types and the wire protocol that the ToGo desktop
// app and the ToGo cloud share. It has no dependencies beyond the standard
// library, so both sides compile the same structs and JSON tags.
package shared

import (
	"encoding/json"
	"time"
)

// Status is where a task sits in its lifetime.
//
// Statuses are a small, closed set so that the AI parser, the sync engine and
// the UI agree on them; the ordering is the order of the board's columns.
type Status string

const (
	// StatusOpen is a task the user has not started.
	StatusOpen Status = "open"
	// StatusDoing is a task in progress.
	StatusDoing Status = "doing"
	// StatusDone is a finished task.
	StatusDone Status = "done"
	// StatusArchived is a task the user put away, kept but out of the way.
	StatusArchived Status = "archived"
)

// Statuses lists every status, in the order a board shows them.
var Statuses = []Status{StatusOpen, StatusDoing, StatusDone, StatusArchived}

// StatusAliases maps the words models and devices use for the statuses onto
// them, so that "todo" or "完成" never reach the store as a status of its own.
var StatusAliases = map[string]Status{
	"todo":        StatusOpen,
	"open":        StatusOpen,
	"pending":     StatusOpen,
	"待办":          StatusOpen,
	"未完成":         StatusOpen,
	"doing":       StatusDoing,
	"in_progress": StatusDoing,
	"progress":    StatusDoing,
	"started":     StatusDoing,
	"进行中":         StatusDoing,
	"done":        StatusDone,
	"completed":   StatusDone,
	"complete":    StatusDone,
	"finished":    StatusDone,
	"完成":          StatusDone,
	"已完成":         StatusDone,
	"archived":    StatusArchived,
	"archive":     StatusArchived,
	"归档":          StatusArchived,
}

// ParseStatus reads a status from text, accepting the aliases above and
// ignoring case and surrounding space. An unknown word is StatusOpen, which is
// where a task without a stated status belongs.
func ParseStatus(s string) Status {
	key := lowerTrim(s)
	if status, ok := StatusAliases[key]; ok {
		return status
	}
	return StatusOpen
}

// ParsePriority reads a priority from text: a number from 0 to 3, or the words
// models use for urgency. An unknown word is PriorityNone.
func ParsePriority(s string) Priority {
	switch lowerTrim(s) {
	case "", "none", "无", "普通", "0":
		return PriorityNone
	case "low", "低", "1":
		return PriorityLow
	case "medium", "mid", "normal", "中", "2":
		return PriorityMedium
	case "high", "urgent", "高", "紧急", "3":
		return PriorityHigh
	}
	return PriorityNone
}

// Valid reports whether s is one of Statuses.
func (s Status) Valid() bool {
	for _, known := range Statuses {
		if s == known {
			return true
		}
	}
	return false
}

// Priority orders what to do first. The zero value is PriorityNone, so a task
// the user never prioritized stays at the bottom without a second field.
type Priority int

const (
	// PriorityNone is a task with no priority.
	PriorityNone Priority = 0
	// PriorityLow is a task that can wait.
	PriorityLow Priority = 1
	// PriorityMedium is an ordinary task.
	PriorityMedium Priority = 2
	// PriorityHigh is a task that matters today.
	PriorityHigh Priority = 3
)

// validPriority reports whether p is a known priority.
func validPriority(p Priority) bool {
	return p >= PriorityNone && p <= PriorityHigh
}

// Task is one thing the user has to do.
//
// The client and the server both keep a Task per row. Fields carry the same
// JSON names everywhere, and the TypeScript client shows the same names, so a
// task that crosses the wire once is the same task on every side.
//
// Sync semantics: Rev is the version of the task, assigned by the server and
// increasing by one on every accepted write. A push names the BaseRev it
// edited and the Fields it changed. The server fast-forwards a write whose
// base is current, merges a stale write field by field, and refuses a stale
// whole-row replace. UpdatedAt is when the server stored the write; a
// client's clock is not a version. DeletedAt marks a tombstone, which stays
// in the log so that every device learns of the deletion and a stale push
// cannot bring the row back.
type Task struct {
	// ID is the task's identifier. The client generates it when it creates the
	// task, so that a task made offline keeps one identifier everywhere and a
	// retried upload does not create a second one.
	ID string `json:"id"`
	// Title is what the user has to do. It is the only required field.
	Title string `json:"title"`
	// Notes is free text about the task, plain or Markdown.
	Notes string `json:"notes,omitempty"`
	// Status is where the task sits.
	Status Status `json:"status"`
	// Priority orders the task. PriorityNone is 0.
	Priority Priority `json:"priority"`
	// DueAt is when the task is due, or the zero time. RFC 3339 on the wire.
	DueAt time.Time `json:"dueAt,omitzero"`
	// RemindAt is when to nudge the user, or the zero time. It is UTC; a
	// repeating reminder steps it forward in the user's time zone.
	RemindAt time.Time `json:"remindAt,omitzero"`
	// RemindRepeat is how a reminder recurs after it fires: "" once, "daily"
	// or "weekly". The clock time stays the wall time of RemindAt.
	RemindRepeat string `json:"remindRepeat,omitempty"`
	// Tags are the task's labels, kept sorted and deduplicated.
	Tags []string `json:"tags,omitempty"`
	// List groups tasks, such as a project or a context ("工作", "家里"). The
	// empty string is the default list.
	List string `json:"list,omitempty"`
	// DoneAt is when the task was completed, or the zero time.
	DoneAt time.Time `json:"doneAt,omitzero"`
	// Source says how the task came to be: "manual", "ai", "voice" or "sync".
	Source string `json:"source,omitempty"`
	// CreatedAt and UpdatedAt are when the task was made and last edited.
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	// DeletedAt marks a task the user deleted. A deleted task is a tombstone:
	// it stays in the data set so that the deletion travels to every device.
	DeletedAt time.Time `json:"deletedAt,omitzero"`
	// Rev is the server-assigned revision. Zero means a server has not
	// accepted the row yet. Clients do not choose it.
	Rev int64 `json:"rev,omitempty"`
	// BaseRev is the revision this edit was made against. It is set on a
	// push and ignored everywhere else. Zero with an empty Fields list is a
	// create.
	BaseRev int64 `json:"baseRev,omitempty"`
	// Fields names what changed since BaseRev. Empty on a push means the
	// whole row, which the server accepts only when BaseRev is current (or
	// the row is new).
	Fields []string `json:"fields,omitempty"`
}

// Deleted reports whether the task is a tombstone.
func (t Task) Deleted() bool { return !t.DeletedAt.IsZero() }

// Done reports whether the task is complete.
func (t Task) Done() bool { return t.Status == StatusDone }

// Normalize fills in what a caller may leave out: the status and priority
// defaults, and a title with no surrounding space. It does not change times.
func (t *Task) Normalize() {
	t.Title = trimSpace(t.Title)
	if t.Status == "" {
		t.Status = StatusOpen
	}
	if !validPriority(t.Priority) {
		t.Priority = PriorityNone
	}
	t.Tags = NormalizeTags(t.Tags)
	t.List = trimSpace(t.List)
	t.RemindRepeat = NormalizeRepeat(t.RemindRepeat)
	if t.Source == "" {
		t.Source = SourceManual
	}
}

// Sources a task records where it came from.
const (
	SourceManual   = "manual"
	SourceAI       = "ai"
	SourceVoice    = "voice"
	SourceTelegram = "telegram"
)

// Memory is one thing the assistant remembers about the user: a preference, a
// standing instruction, a fact, or a summary of a past exchange.
//
// Memories are what make the assistant improve over time: they are folded into
// the prompt of every AI call, so the user teaches the parser once instead of
// repeating themselves in every task.
type Memory struct {
	// ID identifies the memory; the client generates it.
	ID string `json:"id"`
	// Kind is what sort of memory this is.
	Kind MemoryKind `json:"kind"`
	// Text is the memory itself, a sentence or two.
	Text string `json:"text"`
	// Tags are keywords that make the memory relevant, such as "工作" or "早上".
	Tags []string `json:"tags,omitempty"`
	// Pinned memories go into every prompt; unpinned ones only when relevant.
	Pinned bool `json:"pinned,omitempty"`
	// CreatedAt and UpdatedAt date the memory, as a task's dates do.
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	// DeletedAt marks a memory the user forgot. Tombstones stay so that the
	// deletion travels.
	DeletedAt time.Time `json:"deletedAt,omitzero"`
	// Rev, BaseRev and Fields are the memory's sync version, as on a task.
	Rev     int64    `json:"rev,omitempty"`
	BaseRev int64    `json:"baseRev,omitempty"`
	Fields  []string `json:"fields,omitempty"`
}

// Deleted reports whether the memory is a tombstone.
func (m Memory) Deleted() bool { return !m.DeletedAt.IsZero() }

// MemoryKind sorts memories by what they are for.
type MemoryKind string

const (
	// MemoryPreference is how the user likes things, such as "任务默认上午十点提醒".
	MemoryPreference MemoryKind = "preference"
	// MemoryInstruction is a standing order, such as "周末不安排工作".
	MemoryInstruction MemoryKind = "instruction"
	// MemoryFact is something true about the user, such as "在杭州，时区 Asia/Shanghai".
	MemoryFact MemoryKind = "fact"
	// MemorySummary condenses an exchange the assistant should not forget.
	MemorySummary MemoryKind = "summary"
)

// MemoryKinds lists every kind.
var MemoryKinds = []MemoryKind{MemoryPreference, MemoryInstruction, MemoryFact, MemorySummary}

// Valid reports whether k is a known kind.
func (k MemoryKind) Valid() bool {
	for _, known := range MemoryKinds {
		if k == known {
			return true
		}
	}
	return false
}

// MemoryCandidate is a memory the assistant proposes to keep.
type MemoryCandidate struct {
	// Kind is what sort of memory this is.
	Kind MemoryKind `json:"kind"`
	// Text is the memory.
	Text string `json:"text"`
	// Tags make the memory relevant.
	Tags []string `json:"tags,omitempty"`
	// Pinned asks that the memory go into every prompt.
	Pinned bool `json:"pinned,omitempty"`
}

// Empty reports whether the candidate carries nothing worth keeping.
func (c MemoryCandidate) Empty() bool { return trimSpace(c.Text) == "" }

// ---- The draft the assistant fills in ----

// Draft is a task the assistant proposes, with what it understood about it.
//
// The app shows a Draft for the user to confirm or edit before it becomes a
// Task; nothing the model returns is written without the user seeing it.
type Draft struct {
	// Title is the task, as short as a task title should be.
	Title string `json:"title"`
	// Notes is what else the user said, such as the details of a meeting.
	Notes string `json:"notes,omitempty"`
	// Status is where the task starts, usually open.
	Status Status `json:"status"`
	// Priority is how urgent the task is.
	Priority Priority `json:"priority"`
	// DueAt is when the task is due, if the user said so.
	DueAt time.Time `json:"dueAt,omitzero"`
	// RemindAt is when to remind the user, if the user said so.
	RemindAt time.Time `json:"remindAt,omitzero"`
	// RemindRepeat is "", "daily" or "weekly", when the user asked for a
	// repeating reminder.
	RemindRepeat string `json:"remindRepeat,omitempty"`
	// Tags are labels the user's words suggest.
	Tags []string `json:"tags,omitempty"`
	// List is the group the task belongs to.
	List string `json:"list,omitempty"`
	// Confidence, 0 to 1, says how sure the model is about the fields.
	Confidence float64 `json:"confidence,omitempty"`
	// Rationale explains, in one sentence, what the model assumed, so that the
	// user can correct it. It is shown under the draft.
	Rationale string `json:"rationale,omitempty"`
	// Raw is the user's original words, kept so that the draft can be redone.
	Raw string `json:"raw,omitempty"`
	// Source says how the draft came to be: "ai", "voice" or "heuristic".
	Source string `json:"source,omitempty"`
}

// Normalize fills in defaults so that a draft from any parser is coherent.
func (d *Draft) Normalize() {
	d.Title = trimSpace(d.Title)
	if d.Status == "" {
		d.Status = StatusOpen
	}
	if !validPriority(d.Priority) {
		d.Priority = PriorityNone
	}
	d.Tags = NormalizeTags(d.Tags)
	d.RemindRepeat = NormalizeRepeat(d.RemindRepeat)
	if d.Confidence < 0 {
		d.Confidence = 0
	}
	if d.Confidence > 1 {
		d.Confidence = 1
	}
}

// AnalyzeResult is what the server's analyzer answers: one or more drafts, what
// it learned about the user, and any advice it has.
type AnalyzeResult struct {
	// Drafts are the tasks the user's words describe, in the order said.
	Drafts []Draft `json:"drafts"`
	// Memories are memories the analyzer proposes to keep, which the app turns
	// into Memory rows once the user accepts the drafts.
	Memories []MemoryCandidate `json:"memories,omitempty"`
	// Reply is a sentence for the user, such as a question when the words were
	// ambiguous.
	Reply string `json:"reply,omitempty"`
	// Model says which model answered, for the settings screen.
	Model string `json:"model,omitempty"`
}

// ---- Requests and responses of the cloud ----

// RegisterRequest creates an account.
type RegisterRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	Name     string `json:"name,omitempty"`
}

// LoginRequest signs in to an existing account.
type LoginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	// Device names this installation, so the user can see and revoke it.
	Device string `json:"device,omitempty"`
}

// Session is what signing in yields: a bearer token the client keeps in the
// system's credential store, and the account behind it.
type Session struct {
	Token string  `json:"token"`
	User  Account `json:"user"`
}

// Account is the user's profile, as the cloud knows it.
type Account struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	Name  string `json:"name,omitempty"`
	// CreatedAt dates the account.
	CreatedAt time.Time `json:"createdAt"`
}

// PushRequest uploads the changes a device made since it last synced.
type PushRequest struct {
	// Tasks are changed tasks, newest edit per task.
	Tasks []Task `json:"tasks"`
	// Memories are changed memories.
	Memories []Memory `json:"memories,omitempty"`
}

// RowResult is one row after a push: stored, merged into a newer row, or
// refused. Task or Memory is the server's row, so the client can adopt it
// without waiting for the next pull.
type RowResult struct {
	ID      string  `json:"id"`
	Rev     int64   `json:"rev"`
	Applied bool    `json:"applied"`
	Merged  bool    `json:"merged,omitempty"`
	Task    *Task   `json:"task,omitempty"`
	Memory  *Memory `json:"memory,omitempty"`
}

// PushResult reports what the cloud kept and what it refused.
type PushResult struct {
	// ServerTime is the cloud's clock at the moment of the push. It is not
	// the sync cursor; Cursor on the next pull is.
	ServerTime time.Time `json:"serverTime"`
	// TasksApplied and MemoriesApplied count the rows the cloud stored,
	// including ones it merged.
	TasksApplied    int `json:"tasksApplied"`
	MemoriesApplied int `json:"memoriesApplied"`
	// TasksRejected and MemoriesRejected list rows whose base revision was
	// stale and whose fields could not be merged. The matching RowResult
	// carries the server's row.
	TasksRejected    []string `json:"tasksRejected,omitempty"`
	MemoriesRejected []string `json:"memoriesRejected,omitempty"`
	// TaskResults and MemoryResults are one entry per row the client sent.
	TaskResults   []RowResult `json:"taskResults,omitempty"`
	MemoryResults []RowResult `json:"memoryResults,omitempty"`
}

// PullQuery asks for everything with a revision above the cursor.
//
// SinceRev is the revision returned by the previous pull. Zero pulls
// everything. A row is included only when its revision is greater, so a row
// is never skipped and is not returned twice.
type PullQuery struct {
	SinceRev int64 `json:"sinceRev,omitempty"`
	// Limit caps the combined page; zero means the server's default.
	Limit int `json:"limit,omitempty"`
}

// Snapshot is what a pull returns.
type Snapshot struct {
	// ServerTime is the cloud's clock, for display. The cursor is Cursor.
	ServerTime time.Time `json:"serverTime"`
	// Cursor is the highest revision included in this page, or the request's
	// cursor when the page is empty. The next pull passes it as SinceRev.
	Cursor int64 `json:"cursor"`
	// Tasks and Memories are the rows newer than the request cursor,
	// tombstones included, together ordered by revision.
	Tasks    []Task   `json:"tasks"`
	Memories []Memory `json:"memories"`
	// MoreTasks and MoreMemories say that more rows wait. Either one means
	// the client should pull again from Cursor.
	MoreTasks    bool `json:"moreTasks,omitempty"`
	MoreMemories bool `json:"moreMemories,omitempty"`
}

// AnalyzeRequest asks the cloud's assistant to turn words into tasks.
type AnalyzeRequest struct {
	// Text is what the user said or typed.
	Text string `json:"text"`
	// Now anchors relative dates ("tomorrow", "下周一"). The zero time means
	// the server's clock.
	Now time.Time `json:"now,omitzero"`
	// TZ is the user's IANA time zone, such as "Asia/Shanghai".
	TZ string `json:"tz,omitempty"`
	// Locale is the language of the words, such as "zh-Hans".
	Locale string `json:"locale,omitempty"`
	// Lists and Tags are the user's existing values, so the model reuses them
	// instead of inventing new ones.
	Lists []string `json:"lists,omitempty"`
	Tags  []string `json:"tags,omitempty"`
	// Memories are pinned and relevant memories, folded into the prompt.
	Memories []Memory `json:"memories,omitempty"`
	// Source says how the words arrived: "text" or "voice".
	Source string `json:"source,omitempty"`
}

// AnalyzeResponse wraps AnalyzeResult with the request's identifier, so that
// the app can correlate the analysis with the memory it records.
type AnalyzeResponse struct {
	Result AnalyzeResult `json:"result"`
}

// ErrorResponse is the body of every failed API call.
type ErrorResponse struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Codes of ErrorResponse.Code.
const (
	ErrCodeBadRequest   = "bad_request"
	ErrCodeUnauthorized = "unauthorized"
	ErrCodeForbidden    = "forbidden"
	ErrCodeNotFound     = "not_found"
	ErrCodeConflict     = "conflict"
	ErrCodeTooLarge     = "too_large"
	ErrCodeRateLimited  = "rate_limited"
	ErrCodeUpstream     = "upstream"
	ErrCodeInternal     = "internal"
)

// Transcript is a speech-to-text result, as the cloud returns it.
type Transcript struct {
	// Text is what was said.
	Text string `json:"text"`
	// DurationMs is how long the audio runs, when the service says so.
	DurationMs int `json:"durationMs,omitempty"`
	// Service names the recognizer that answered.
	Service string `json:"service,omitempty"`
}

// TelegramStatus is the link between an account and a Telegram chat.
//
// A connect call fills Code and URL. The URL is a one-time deep link
// (https://t.me/<bot>?start=<code>). A later read reports Linked once the
// bot has seen that /start.
type TelegramStatus struct {
	// Linked says a chat is bound to the account.
	Linked bool `json:"linked"`
	// Bot is the bot's username, without "@".
	Bot string `json:"bot,omitempty"`
	// URL is the deep link the user opens to finish connecting.
	URL string `json:"url,omitempty"`
	// Code is the one-time start payload. It is also embedded in URL.
	Code string `json:"code,omitempty"`
	// ExpiresAt is when an unused code stops working.
	ExpiresAt time.Time `json:"expiresAt,omitzero"`
	// Chat is the linked Telegram username, when the user has one.
	Chat string `json:"chat,omitempty"`
}

// Health is the cloud's answer to a health check.
type Health struct {
	// OK says the process is up.
	OK bool `json:"ok"`
	// Version is the server's version.
	Version string `json:"version"`
	// AI reports whether an LLM is configured.
	AI bool `json:"ai"`
	// ASR reports whether a speech recognizer is configured.
	ASR bool `json:"asr"`
	// Time is the server's clock.
	Time time.Time `json:"time"`
}

// ---- JSON helpers ----

// MarshalJSON keeps a task's times in RFC 3339 with a fixed precision, so that
// two devices marshaling the same task produce the same bytes, which makes the
// sync engine's comparisons cheap and its conflicts deterministic.
func (t Task) MarshalJSON() ([]byte, error) {
	type alias Task
	a := alias(t)
	a.CreatedAt = a.CreatedAt.UTC().Truncate(time.Millisecond)
	a.UpdatedAt = a.UpdatedAt.UTC().Truncate(time.Millisecond)
	a.DueAt = normalizeTime(a.DueAt)
	a.RemindAt = normalizeTime(a.RemindAt)
	a.DoneAt = normalizeTime(a.DoneAt)
	a.DeletedAt = normalizeTime(a.DeletedAt)
	return json.Marshal(a)
}

// UnmarshalJSON parses a task as MarshalJSON writes it.
func (t *Task) UnmarshalJSON(b []byte) error {
	type alias Task
	var a alias
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	*t = Task(a)
	return nil
}

// MarshalJSON keeps memories to the millisecond, as tasks are.
func (m Memory) MarshalJSON() ([]byte, error) {
	type alias Memory
	a := alias(m)
	a.CreatedAt = a.CreatedAt.UTC().Truncate(time.Millisecond)
	a.UpdatedAt = a.UpdatedAt.UTC().Truncate(time.Millisecond)
	a.DeletedAt = normalizeTime(a.DeletedAt)
	return json.Marshal(a)
}

// UnmarshalJSON parses a memory as MarshalJSON writes it.
func (m *Memory) UnmarshalJSON(b []byte) error {
	type alias Memory
	var a alias
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	*m = Memory(a)
	return nil
}

// normalizeTime zeroes the UTC offset and the sub-millisecond digits of t, and
// keeps the zero time zero.
func normalizeTime(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return t.UTC().Truncate(time.Millisecond)
}

// NormalizeTime is normalizeTime for callers outside this package.
func NormalizeTime(t time.Time) time.Time { return normalizeTime(t) }

// NormalizeTags sorts and deduplicates tags, dropping the empty ones, so that
// the same tags always compare equal.
func NormalizeTags(tags []string) []string {
	if len(tags) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(tags))
	out := make([]string, 0, len(tags))
	for _, tag := range tags {
		tag = trimSpace(tag)
		if tag == "" {
			continue
		}
		if _, ok := seen[tag]; ok {
			continue
		}
		seen[tag] = struct{}{}
		out = append(out, tag)
	}
	if len(out) == 0 {
		return nil
	}
	sortStrings(out)
	return out
}

// trimSpace is strings.TrimSpace, kept here so the package imports little.
func trimSpace(s string) string {
	start := 0
	for start < len(s) && isSpace(s[start]) {
		start++
	}
	end := len(s)
	for end > start && isSpace(s[end-1]) {
		end--
	}
	return s[start:end]
}

func isSpace(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\r', '\v', '\f':
		return true
	}
	return false
}

// sortStrings is a small insertion sort, which is quick for the short label
// lists tasks carry and keeps the package dependency free.
func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// lowerTrim lowercases ASCII letters and trims space, for the aliases above.
func lowerTrim(s string) string {
	s = trimSpace(s)
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}
