package shared

import (
	"testing"
	"time"
)

func TestNextReminderKeepsWallClockAcrossDST(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip("no tz database")
	}
	// 2026-03-08 is the US spring-forward. 09:00 the day before must still
	// be 09:00 the day after, not 10:00.
	start := time.Date(2026, 3, 7, 9, 0, 0, 0, loc)
	next, ok := StepReminder(start, RepeatDaily, loc)
	if !ok {
		t.Fatal("expected a step")
	}
	got := next.In(loc)
	if got.Hour() != 9 || got.Day() != 8 {
		t.Fatalf("next = %s, want 09:00 on Mar 8", got)
	}

	// A week of downtime jumps to the next future slot, once.
	after := time.Date(2026, 3, 12, 10, 0, 0, 0, loc)
	jumped, ok := NextReminder(start, RepeatDaily, loc, after)
	if !ok {
		t.Fatal("expected a future slot")
	}
	got = jumped.In(loc)
	if got.Hour() != 9 || got.Day() != 13 {
		t.Fatalf("jumped = %s, want 09:00 on Mar 13", got)
	}
}

func TestNextReminderWeekly(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	start := time.Date(2026, 3, 6, 9, 0, 0, 0, loc) // a Friday
	next, ok := StepReminder(start, RepeatWeekly, loc)
	if !ok {
		t.Fatal("expected a step")
	}
	got := next.In(loc)
	if got.Weekday() != time.Friday || got.Day() != 13 || got.Hour() != 9 {
		t.Fatalf("next = %s", got)
	}
	if _, ok := StepReminder(start, "", loc); ok {
		t.Fatal("a one-shot has no next occurrence")
	}
}

func TestNormalizeRepeat(t *testing.T) {
	if NormalizeRepeat(" 每天 ") != RepeatDaily || NormalizeRepeat("weekly") != RepeatWeekly {
		t.Fatal("repeat words were not canonicalized")
	}
	if NormalizeRepeat("hourly") != "" {
		t.Fatal("unknown repeat should be a one-shot")
	}
}
