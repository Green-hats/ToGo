package shared

import (
	"testing"
	"time"
)

func TestNormalizeTags(t *testing.T) {
	got := NormalizeTags([]string{" 工作 ", "家人", "工作", "", "家 人"})
	want := []string{"家 人", "家人", "工作"} // sorted by byte order
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	if NormalizeTags(nil) != nil {
		t.Fatal("nil tags should stay nil")
	}
}

func TestTaskNormalize(t *testing.T) {
	task := Task{Title: "  买牛奶  ", Priority: 99}
	task.Normalize()
	if task.Title != "买牛奶" {
		t.Fatalf("title = %q", task.Title)
	}
	if task.Status != StatusOpen {
		t.Fatalf("status = %q", task.Status)
	}
	if task.Priority != PriorityNone {
		t.Fatalf("priority = %d", task.Priority)
	}
	if task.Source != SourceManual {
		t.Fatalf("source = %q", task.Source)
	}
}

func TestTaskJSONKeepsMilliseconds(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.FixedZone("CST", 8*3600))
	task := Task{ID: "a", Title: "b", CreatedAt: now, UpdatedAt: now, DueAt: now}
	raw, err := task.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	var back Task
	if err := back.UnmarshalJSON(raw); err != nil {
		t.Fatal(err)
	}
	if back.CreatedAt.Nanosecond() != 123000000 {
		t.Fatalf("nanoseconds = %d", back.CreatedAt.Nanosecond())
	}
	if back.CreatedAt.Location() != time.UTC {
		t.Fatalf("location = %v", back.CreatedAt.Location())
	}
	if !back.DueAt.Equal(now.Truncate(time.Millisecond)) {
		t.Fatalf("due = %v", back.DueAt)
	}
	// A zero due stays zero, which the omitzero tag then drops.
	if !back.RemindAt.IsZero() {
		t.Fatalf("remind = %v", back.RemindAt)
	}
}

func TestStatusValid(t *testing.T) {
	for _, s := range Statuses {
		if !s.Valid() {
			t.Fatalf("%q should be valid", s)
		}
	}
	if Status("finished").Valid() {
		t.Fatal("unknown status should be invalid")
	}
}
