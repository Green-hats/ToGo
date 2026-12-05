package main

import (
	"errors"
	"strings"
	"time"

	"togo/shared"
)

// TaskInput is what the page sends to create or change a task.
//
// It describes the task as the editor shows it, so an update replaces the
// fields it carries rather than patching them: clearing the notes field and
// saving really does clear the notes. The times are pointers because "no time"
// and "leave the time alone" have to be tellable apart between the two calls
// the editor makes, and because a cleared date input sends nothing at all.
type TaskInput struct {
	ID           string   `json:"id,omitempty"`
	Title        string   `json:"title"`
	Notes        string   `json:"notes,omitempty"`
	Status       string   `json:"status,omitempty"`
	Priority     *int     `json:"priority,omitempty"`
	DueAt        *string  `json:"dueAt,omitempty"`
	RemindAt     *string  `json:"remindAt,omitempty"`
	RemindRepeat *string  `json:"remindRepeat,omitempty"`
	Tags         []string `json:"tags,omitempty"`
	List         string   `json:"list,omitempty"`
	Source       string   `json:"source,omitempty"`
}

// MemoryInput is what the page sends to create or change a memory.
type MemoryInput struct {
	ID     string   `json:"id,omitempty"`
	Kind   string   `json:"kind,omitempty"`
	Text   string   `json:"text"`
	Tags   []string `json:"tags,omitempty"`
	Pinned bool     `json:"pinned,omitempty"`
}

// ErrNoTitle is returned when a task would have no title.
var ErrNoTitle = errors.New("任务需要一个标题")

// apply writes the input over the task. It returns an error rather than
// storing something the list could not show, such as a task with no title.
func (in TaskInput) apply(t *shared.Task, now time.Time) error {
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return ErrNoTitle
	}
	t.Title = title
	t.Notes = in.Notes
	if in.Status != "" {
		t.Status = shared.ParseStatus(in.Status)
	}
	if in.Priority != nil {
		t.Priority = shared.Priority(*in.Priority)
	}
	if in.DueAt != nil {
		at, err := parseOptionalTime(*in.DueAt)
		if err != nil {
			return err
		}
		t.DueAt = at
	}
	if in.RemindAt != nil {
		at, err := parseOptionalTime(*in.RemindAt)
		if err != nil {
			return err
		}
		t.RemindAt = at
	}
	if in.RemindRepeat != nil {
		t.RemindRepeat = shared.NormalizeRepeat(*in.RemindRepeat)
	}
	// No tags and an empty list of tags mean the same thing here, so the input
	// always wins: the editor shows every tag the task has.
	t.Tags = shared.NormalizeTags(in.Tags)
	// The list is part of what the editor shows, so an empty list means the
	// task belongs to the default one.
	t.List = strings.TrimSpace(in.List)
	if in.Source != "" {
		t.Source = in.Source
	}
	// Timestamps and source: a change made here is the newest version.
	t.UpdatedAt = now
	if t.Status == shared.StatusDone {
		if t.DoneAt.IsZero() {
			t.DoneAt = now
		}
	} else {
		t.DoneAt = time.Time{}
	}
	t.Normalize()
	return nil
}

// parseOptionalTime reads an RFC 3339 time, or "" for none. It also accepts
// the "YYYY-MM-DD" and "YYYY-MM-DDTHH:MM" forms that <input type="datetime-local">
// sends, in the local zone.
func parseOptionalTime(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if t, err := time.ParseInLocation("2006-01-02T15:04", s, time.Local); err == nil {
		return t, nil
	}
	if t, err := time.ParseInLocation("2006-01-02T15:04:05", s, time.Local); err == nil {
		return t, nil
	}
	if t, err := time.ParseInLocation("2006-01-02", s, time.Local); err == nil {
		return t, nil
	}
	return time.Time{}, errors.New("时间格式不正确：" + s)
}

// TaskView is a task as the page shows it: the task's own fields, plus what
// the UI derives for display, computed here so that the page and any future
// client agree on what "明天 15:00" means.
//
// The fields are declared flat rather than embedded, because the generated
// TypeScript client describes a flat struct faithfully and an embedded one
// less so.
type TaskView struct {
	ID           string   `json:"id"`
	Title        string   `json:"title"`
	Notes        string   `json:"notes,omitempty"`
	Status       string   `json:"status"`
	Priority     int      `json:"priority"`
	DueAt        string   `json:"dueAt,omitempty"`
	RemindAt     string   `json:"remindAt,omitempty"`
	RemindRepeat string   `json:"remindRepeat,omitempty"`
	Tags         []string `json:"tags,omitempty"`
	List         string   `json:"list,omitempty"`
	DoneAt       string   `json:"doneAt,omitempty"`
	Source       string   `json:"source,omitempty"`
	CreatedAt    string   `json:"createdAt"`
	UpdatedAt    string   `json:"updatedAt"`

	// Overdue says the due time passed and the task is not done.
	Overdue bool `json:"overdue"`
	// DueLabel is the task's due time in the user's language, such as
	// "今天 15:00" or "3月5日 周四".
	DueLabel string `json:"dueLabel,omitempty"`
	// DueDay is "today", "tomorrow", "overdue", "later" or "", for grouping.
	DueDay string `json:"dueDay,omitempty"`
	// PriorityLabel is the priority as a word the UI shows.
	PriorityLabel string `json:"priorityLabel,omitempty"`
}

// viewFor decorates a task for the UI.
func viewFor(t shared.Task, now time.Time) TaskView {
	view := TaskView{
		ID:           t.ID,
		Title:        t.Title,
		Notes:        t.Notes,
		Status:       string(t.Status),
		Priority:     int(t.Priority),
		DueAt:        timeString(t.DueAt),
		RemindAt:     timeString(t.RemindAt),
		RemindRepeat: t.RemindRepeat,
		Tags:         t.Tags,
		List:         t.List,
		DoneAt:       timeString(t.DoneAt),
		Source:       t.Source,
		CreatedAt:    timeString(t.CreatedAt),
		UpdatedAt:    timeString(t.UpdatedAt),
	}
	view.PriorityLabel = priorityLabel(t.Priority)
	if t.DueAt.IsZero() || t.Deleted() {
		return view
	}
	if !t.Done() && t.DueAt.Before(now) {
		view.Overdue = true
	}
	view.DueLabel, view.DueDay = dueWords(t.DueAt, now)
	return view
}

// timeString writes a time for the page, or "" for the zero time.
func timeString(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}

// priorityLabel names a priority in the user's language.
func priorityLabel(p shared.Priority) string {
	switch p {
	case shared.PriorityHigh:
		return "高"
	case shared.PriorityMedium:
		return "中"
	case shared.PriorityLow:
		return "低"
	}
	return ""
}

// dueWords describes a due time the way a person would say it, and buckets it
// for the list's sections.
func dueWords(due, now time.Time) (label, day string) {
	local := due.In(now.Location())
	nowLocal := now.In(now.Location())
	start := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, nowLocal.Location())
	dueStart := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, local.Location())
	days := int(dueStart.Sub(start).Hours() / 24)
	clock := local.Format("15:04")
	if clock == "23:59" {
		// A due time of 23:59 is how "sometime today" is stored.
		clock = ""
	}

	switch {
	case days < 0:
		day = "overdue"
		label = "已过期"
		if clock != "" {
			label += " " + clock
		}
	case days == 0:
		day = "today"
		label = "今天"
		if clock != "" {
			label += " " + clock
		}
	case days == 1:
		day = "tomorrow"
		label = "明天"
		if clock != "" {
			label += " " + clock
		}
	default:
		day = "later"
		label = local.Format("1月2日")
		if days < 7 {
			label += " " + weekdayName(local.Weekday())
		}
		if clock != "" {
			label += " " + clock
		}
	}
	return label, day
}

// weekdayName is the Chinese name of a weekday.
func weekdayName(d time.Weekday) string {
	names := [...]string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}
	if int(d) >= 0 && int(d) < len(names) {
		return names[d]
	}
	return ""
}
