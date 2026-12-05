package main

import (
	"testing"
	"time"

	"togo/shared"
)

func TestReminderInstantSkipsDoneAndPrefersRemindAt(t *testing.T) {
	due := time.Date(2026, 3, 5, 7, 0, 0, 0, time.UTC)
	remind := due.Add(-30 * time.Minute)
	task := shared.Task{Title: "交作业", Status: shared.StatusOpen, DueAt: due, RemindAt: remind}
	at, ok := reminderInstant(task, 10*time.Minute)
	if !ok || !at.Equal(remind) {
		t.Fatalf("instant = %s %v, want the reminder", at, ok)
	}
	task.RemindAt = time.Time{}
	at, ok = reminderInstant(task, 30*time.Minute)
	if !ok || !at.Equal(due.Add(-30*time.Minute)) {
		t.Fatalf("lead = %s", at)
	}
	task.Status = shared.StatusDone
	if _, ok := reminderInstant(task, 0); ok {
		t.Fatal("a finished task should not remind")
	}
	task.Status = shared.StatusOpen
	task.DeletedAt = due
	if _, ok := reminderInstant(task, 0); ok {
		t.Fatal("a deleted task should not remind")
	}
}

func TestReminderBodyIsChinese(t *testing.T) {
	task := shared.Task{
		Title: "交作业", DueAt: time.Date(2026, 3, 5, 7, 0, 0, 0, time.UTC),
		RemindRepeat: shared.RepeatDaily,
	}
	body := reminderBody(task)
	if body == "" || !contains(body, "该去做了") || !contains(body, "截止") || !contains(body, "每天") {
		t.Fatalf("body = %q", body)
	}
}

func contains(s, part string) bool {
	return len(part) == 0 || (len(s) >= len(part) && indexOf(s, part) >= 0)
}

func indexOf(s, part string) int {
	for i := 0; i+len(part) <= len(s); i++ {
		if s[i:i+len(part)] == part {
			return i
		}
	}
	return -1
}
