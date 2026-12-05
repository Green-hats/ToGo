package main

import (
	"testing"
	"time"

	"togo/shared"
)

func TestDueWords(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 3, 4, 9, 0, 0, 0, loc) // a Wednesday
	cases := []struct {
		due     time.Time
		label   string
		day     string
	}{
		{time.Date(2026, 3, 4, 15, 0, 0, 0, loc), "今天 15:00", "today"},
		{time.Date(2026, 3, 4, 23, 59, 0, 0, loc), "今天", "today"},
		{time.Date(2026, 3, 5, 10, 30, 0, 0, loc), "明天 10:30", "tomorrow"},
		{time.Date(2026, 3, 6, 12, 0, 0, 0, loc), "3月6日 周五 12:00", "later"},
		{time.Date(2026, 3, 20, 12, 0, 0, 0, loc), "3月20日 12:00", "later"},
		{time.Date(2026, 3, 2, 9, 0, 0, 0, loc), "已过期 09:00", "overdue"},
	}
	for _, c := range cases {
		label, day := dueWords(c.due, now)
		if label != c.label || day != c.day {
			t.Errorf("dueWords(%v) = (%q, %q), want (%q, %q)", c.due, label, day, c.label, c.day)
		}
	}
}

func TestParseOptionalTime(t *testing.T) {
	ok := []string{"", "2026-03-05T15:04:05+08:00", "2026-03-05T15:04", "2026-03-05"}
	for _, s := range ok {
		if _, err := parseOptionalTime(s); err != nil {
			t.Errorf("parseOptionalTime(%q): %v", s, err)
		}
	}
	for _, s := range []string{"yesterday", "2026/03/05", "15:04"} {
		if _, err := parseOptionalTime(s); err == nil {
			t.Errorf("parseOptionalTime(%q) should fail", s)
		}
	}
	if got, err := parseOptionalTime(""); err != nil || !got.IsZero() {
		t.Errorf("an empty time should be the zero time, got %v %v", got, err)
	}
}

func TestTaskInputClearsDoneAt(t *testing.T) {
	now := time.Date(2026, 3, 4, 9, 0, 0, 0, time.UTC)
	task := mustTask(TaskInput{Title: "x", Status: "done"})
	if task.Status != "done" || task.DoneAt.IsZero() {
		t.Fatalf("completing should stamp DoneAt: %+v", task)
	}
	// Reopening clears it.
	in := TaskInput{ID: task.ID, Title: "x", Status: "open"}
	if err := in.apply(&task, now); err != nil {
		t.Fatal(err)
	}
	if !task.DoneAt.IsZero() {
		t.Fatalf("reopening should clear DoneAt: %v", task.DoneAt)
	}
}

func TestTaskInputReplacesWhatTheEditorShows(t *testing.T) {
	now := time.Date(2026, 3, 4, 9, 0, 0, 0, time.UTC)
	task := mustTask(TaskInput{
		Title: "写周报", Notes: "给张总", Priority: ptr(3),
		Tags: []string{"工作"}, List: "工作", Status: "doing",
	})
	// The editor sends every field it shows, so saving it with the notes and
	// the list cleared really does clear them.
	if err := (TaskInput{Title: "写月报", Status: "doing"}).apply(&task, now); err != nil {
		t.Fatal(err)
	}
	if task.Title != "写月报" {
		t.Fatalf("title = %q", task.Title)
	}
	if task.Notes != "" || task.List != "" || len(task.Tags) != 0 {
		t.Fatalf("cleared fields should stay cleared: %+v", task)
	}
	// The priority stays, because the editor always sends it and "0" is a
	// value of its own: a nil pointer is the only way to leave it alone.
	if task.Priority != 3 {
		t.Fatalf("priority = %d", task.Priority)
	}
}

func TestPriorityLabel(t *testing.T) {
	want := map[int]string{0: "", 1: "低", 2: "中", 3: "高"}
	for p, label := range want {
		if got := priorityLabel(shared.Priority(p)); got != label {
			t.Fatalf("priorityLabel(%d) = %q, want %q", p, got, label)
		}
	}
}

// mustTask applies an input to a fresh task, which the tests below compare.
func mustTask(in TaskInput) shared.Task {
	now := time.Date(2026, 3, 4, 9, 0, 0, 0, time.UTC)
	task := shared.Task{ID: "t", Status: shared.StatusOpen, CreatedAt: now}
	if err := in.apply(&task, now); err != nil {
		panic(err)
	}
	return task
}
