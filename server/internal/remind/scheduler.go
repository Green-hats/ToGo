package remind

import (
	"context"
	"log/slog"
	"time"

	"togo/server/store"
)

// staleAfter is how late a reminder may be and still be worth sending. Older
// than this, the occurrence is marked handled without a message and a repeat
// jumps to the next future slot. A day is long enough for a restart, and short
// enough that upgrading the server does not dump a month of old nudges.
const staleAfter = 24 * time.Hour

// Scheduler sends due reminders and moves repeating ones forward.
//
// Each occurrence is claimed in SQLite before it is treated as done. A restart
// sees the claim and does not send it again. A send that failed leaves the
// claim unsent, so the next tick tries once more and does not move the series
// until the send succeeds (or the occurrence is skipped).
type Scheduler struct {
	Store *store.Store
	Send  Sender
	Now   func() time.Time
	Every time.Duration
	Log   *slog.Logger
}

// Run ticks until ctx is cancelled. The first tick runs immediately, so a
// reminder that came due while the process was down is not waited on.
func (s *Scheduler) Run(ctx context.Context) {
	every := s.Every
	if every <= 0 {
		every = 15 * time.Second
	}
	s.Tick(ctx)
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.Tick(ctx)
		}
	}
}

// Tick handles every reminder that is due at the scheduler's clock.
func (s *Scheduler) Tick(ctx context.Context) {
	if s.Store == nil {
		return
	}
	now := s.now()
	due, err := s.Store.DueReminders(ctx, now, 100)
	if err != nil {
		s.log().Warn("list due reminders", "err", err)
		return
	}
	for _, item := range due {
		s.fire(ctx, item, now)
	}
}

func (s *Scheduler) fire(ctx context.Context, item store.DueReminder, now time.Time) {
	task := item.Task
	if task.Done() || task.Deleted() || task.RemindAt.IsZero() || task.RemindAt.After(now) {
		return
	}
	occ := task.RemindAt.UTC().UnixMilli()
	sent, err := s.Store.ClaimReminder(ctx, item.UserID, task.ID, occ, now)
	if err != nil {
		s.log().Warn("claim reminder", "err", err, "task", task.ID)
		return
	}
	if sent {
		return
	}
	loc := s.location(ctx, item.UserID)
	stale := now.Sub(task.RemindAt) > staleAfter
	chatID, linked := s.chat(ctx, item.UserID)
	if !stale && linked && s.Send != nil {
		if err := s.Send.Send(ctx, chatID, Compose(task, now, loc)); err != nil {
			// Leave the claim unsent. The next tick retries this occurrence
			// and does not step a repeating reminder twice.
			s.log().Warn("send reminder", "err", err, "task", task.ID)
			return
		}
	}
	next, resume, advance := nextAfterFire(task.RemindAt, item.ResumeAt, task.RemindRepeat, now, loc)
	if !advance {
		next = time.Time{}
	}
	if err := s.Store.CompleteReminder(ctx, item.UserID, task.ID, occ, next, resume, now); err != nil {
		s.log().Warn("complete reminder", "err", err, "task", task.ID)
	}
}

func (s *Scheduler) chat(ctx context.Context, userID string) (int64, bool) {
	link, ok, err := s.Store.TelegramLinkByUser(ctx, userID)
	if err != nil || !ok || link.ChatID == 0 {
		return 0, false
	}
	return link.ChatID, true
}

func (s *Scheduler) location(ctx context.Context, userID string) *time.Location {
	tz, err := s.Store.UserTZ(ctx, userID)
	if err != nil || tz == "" {
		return time.UTC
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return time.UTC
	}
	return loc
}

func (s *Scheduler) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *Scheduler) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}
