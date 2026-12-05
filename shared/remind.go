package shared

import (
	"strings"
	"time"
)

// Repeat values stored on a task. The empty string is a one-shot reminder.
const (
	RepeatDaily  = "daily"
	RepeatWeekly = "weekly"
)

// NormalizeRepeat canonicalizes a repeat rule. Anything else, including a
// blank, is a one-shot reminder.
func NormalizeRepeat(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case RepeatDaily, "day", "每天", "每日":
		return RepeatDaily
	case RepeatWeekly, "week", "每周", "每星期":
		return RepeatWeekly
	default:
		return ""
	}
}

// StepReminder returns the next occurrence one period after at, in loc,
// keeping the wall-clock time. ok is false when repeat is not a known rule.
//
// The step is a calendar day or week, not 24 hours, so a daily 09:00 stays
// 09:00 across a daylight-saving change.
func StepReminder(at time.Time, repeat string, loc *time.Location) (time.Time, bool) {
	days, ok := repeatDays(repeat)
	if !ok {
		return time.Time{}, false
	}
	if loc == nil {
		loc = time.UTC
	}
	lt := at.In(loc)
	next := time.Date(lt.Year(), lt.Month(), lt.Day()+days, lt.Hour(), lt.Minute(), lt.Second(), 0, loc)
	return next.UTC(), true
}

// NextReminder returns the earliest occurrence strictly after `after`. It
// walks forward from at, so a process that was down skips the slots it
// missed instead of sending one message per missed day.
func NextReminder(at time.Time, repeat string, loc *time.Location, after time.Time) (time.Time, bool) {
	next, ok := StepReminder(at, repeat, loc)
	if !ok {
		return time.Time{}, false
	}
	// A bound keeps a corrupt timestamp from looping. A weekly reminder
	// covers centuries well inside this.
	for i := 0; i < 366*20 && !next.After(after); i++ {
		stepped, ok := StepReminder(next, repeat, loc)
		if !ok {
			return time.Time{}, false
		}
		next = stepped
	}
	if !next.After(after) {
		return time.Time{}, false
	}
	return next, true
}

func repeatDays(repeat string) (int, bool) {
	switch NormalizeRepeat(repeat) {
	case RepeatDaily:
		return 1, true
	case RepeatWeekly:
		return 7, true
	default:
		return 0, false
	}
}
