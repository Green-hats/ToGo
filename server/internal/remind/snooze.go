package remind

import (
	"time"

	"togo/shared"
)

// SnoozeFor is how long "稍后提醒" waits. A repeating series keeps its clock:
// the snooze is one extra ping, then the next real slot.
const SnoozeFor = 30 * time.Minute

// PlanSnooze chooses the next reminder time. For a one-shot, that is half an
// hour from now. For a repeat, it is half an hour from now only when that is
// still before the next series slot; otherwise it skips ahead to that slot.
// resume is the series slot to restore after the snooze fires, or zero when
// there is nothing to restore.
func PlanSnooze(remindAt, resume time.Time, repeat string, now time.Time, loc *time.Location) (next, nextResume time.Time) {
	snoozeAt := now.Add(SnoozeFor).UTC()
	if shared.NormalizeRepeat(repeat) == "" {
		return snoozeAt, time.Time{}
	}
	series := resume
	if series.IsZero() {
		stepped, ok := shared.StepReminder(remindAt, repeat, loc)
		if !ok {
			return snoozeAt, time.Time{}
		}
		series = stepped
	}
	for i := 0; i < 400 && !series.After(snoozeAt); i++ {
		stepped, ok := shared.StepReminder(series, repeat, loc)
		if !ok {
			break
		}
		series = stepped
	}
	if !snoozeAt.Before(series) {
		return series, time.Time{}
	}
	return snoozeAt, series
}

// nextAfterFire is where a reminder goes once this occurrence has been handled.
// A snooze restores its series slot. A repeat otherwise jumps to the next
// future slot. A one-shot stays where it is; the fire row stops a second send.
func nextAfterFire(remindAt, resume time.Time, repeat string, now time.Time, loc *time.Location) (time.Time, time.Time, bool) {
	if !resume.IsZero() && resume.After(now) {
		return resume.UTC(), time.Time{}, true
	}
	if shared.NormalizeRepeat(repeat) == "" {
		return time.Time{}, time.Time{}, false
	}
	next, ok := shared.NextReminder(remindAt, repeat, loc, now)
	if !ok {
		return time.Time{}, time.Time{}, false
	}
	return next, time.Time{}, true
}
