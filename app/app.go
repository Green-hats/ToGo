package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	stdmutex "sync"
	"time"

	"github.com/egoist/mygo"

	syncpkg "togo/app/internal/sync"
	"togo/shared"
)

// lanState tracks whether the machine is online.
var lanState struct {
	mu    stdmutex.Mutex
	value bool
}

// Online reports the machine's last known network status.
func (s *Store) Online() bool {
	lanState.mu.Lock()
	defer lanState.mu.Unlock()
	return lanState.value
}

// SignedIn reports whether the device holds a token for the configured cloud.
func (s *Store) SignedIn() bool {
	if s.eng == nil || s.eng.Client == nil || s.eng.Client.BaseURL == "" {
		return false
	}
	token, err := s.db.Get(syncpkg.TokenKey)
	return err == nil && token != ""
}

// mustContext is a background context, for calls from a menu, a timer or a
// goroutine, none of which have a caller's context to honour.
func mustContext() context.Context { return context.Background() }

// contextWithTimeout bounds work that talks to the network.
func contextWithTimeout(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d)
}

// itoa formats a small non-negative number.
func itoa(n int) string { return fmt.Sprint(max(n, 0)) }

// readFile reads a file: the tray and the resources directory.
func readFile(path string) ([]byte, error) { return os.ReadFile(path) }

// requestSync asks for a sync soon, without waiting for it: the page must not
// block on the network when the user ticks a checkbox.
func (s *Store) requestSync() {
	if !s.SignedIn() {
		return
	}
	s.mu.Lock()
	if s.syncing {
		s.mu.Unlock()
		return
	}
	s.syncing = true
	s.mu.Unlock()
	go func() {
		// Let a burst of edits settle before spending a round trip.
		time.Sleep(400 * time.Millisecond)
		ctx, cancel := contextWithTimeout(45 * time.Second)
		defer cancel()
		_, err := s.eng.Sync(ctx)
		s.mu.Lock()
		s.syncing = false
		s.mu.Unlock()
		if err != nil {
			slog.Debug("sync after change", "err", err)
		}
	}()
}

// watchNetwork follows the machine's network status and tells the page, so
// that the status line can say "离线" instead of showing a failed sync.
func watchNetwork(store *Store) {
	mygo.Network.OnChanged(func(status mygo.NetworkStatus) {
		lanState.mu.Lock()
		lanState.value = status.Online
		lanState.mu.Unlock()
		state := "idle"
		if !status.Online {
			state = "offline"
		}
		SyncState.Broadcast(SyncStatus{State: state})
	})
	status := mygo.Network.Status()
	lanState.mu.Lock()
	lanState.value = status.Online
	lanState.mu.Unlock()
}

// installReminders shows a notification when a reminder comes due.
//
// The check runs every 30 seconds rather than scheduling a timer per task,
// which keeps it correct when the list changes under it: a task moved, deleted
// or completed stops reminding without anything to cancel. Each occurrence is
// recorded in the local database, so a restart does not show it again.
//
// MyGo's notification API is used when the platform has one. Otherwise the
// page shows a Web Notification from the same event, still driven by the
// local database, so it works offline. Telegram is a separate channel and
// is not suppressed: each one fires once.
func installReminders(store *Store, window *mygo.Window) {
	native := mygo.NotificationsSupported()
	if !native {
		slog.Info("system notifications are not available: the page will show them")
	}
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			deliverReminders(store, window, native)
		}
	}()
}

// reminderLead is how long before a due time to nudge when the task has no
// reminder of its own. The setting is minutes; a negative value is ignored.
func reminderLead(store *Store) time.Duration {
	minutes := store.GetSettings().ReminderMinutes
	if minutes <= 0 {
		return 0
	}
	return time.Duration(minutes) * time.Minute
}

func deliverReminders(store *Store, window *mygo.Window, native bool) {
	ctx := mustContext()
	tasks, err := store.db.Tasks(ctx)
	if err != nil {
		return
	}
	now := time.Now()
	lead := reminderLead(store)
	for _, task := range tasks {
		at, ok := reminderInstant(task, lead)
		if !ok || at.After(now) || now.Sub(at) > 6*time.Hour {
			continue
		}
		occ := at.UTC().UnixMilli()
		seen, err := store.db.ReminderSeen(ctx, task.ID, occ)
		if err != nil || seen {
			continue
		}
		notice := ReminderNotice{Title: task.Title, Body: reminderBody(task), TaskID: task.ID}
		if native {
			if err := showNativeReminder(window, notice); err != nil {
				slog.Debug("notification", "err", err)
				continue
			}
		} else {
			ReminderDue.Broadcast(notice)
		}
		if err := store.db.MarkReminderSeen(ctx, task.ID, occ); err != nil {
			continue
		}
		// A signed-in device leaves the next occurrence to the server, so the
		// two sides do not both move the same reminder. Offline, this device
		// is the only clock.
		if task.RemindRepeat != "" && !task.RemindAt.IsZero() && !store.SignedIn() {
			advanceLocalReminder(store, task, now)
		}
	}
}

func showNativeReminder(window *mygo.Window, notice ReminderNotice) error {
	n := mygo.NewNotification(mygo.NotificationOptions{
		ID:    "task:" + notice.TaskID,
		Title: notice.Title,
		Body:  notice.Body,
	})
	n.OnClick(func() {
		if window != nil {
			window.Show()
			window.Focus()
		}
		ShowView.Broadcast("list")
		n.Close()
	})
	return n.Show()
}

func advanceLocalReminder(store *Store, task shared.Task, now time.Time) {
	loc := time.Local
	if tz := store.GetSettings().TimeZone; tz != "" {
		if loaded, err := time.LoadLocation(tz); err == nil {
			loc = loaded
		}
	}
	next, ok := shared.NextReminder(task.RemindAt, task.RemindRepeat, loc, now)
	if !ok {
		return
	}
	ctx := mustContext()
	current, err := store.db.Task(ctx, task.ID)
	if err != nil || current.Deleted() || current.Done() {
		return
	}
	// A newer edit of the reminder wins over this automatic step.
	if !current.RemindAt.Equal(task.RemindAt) {
		return
	}
	current.RemindAt = next
	stamp := now.UTC()
	if !stamp.After(current.UpdatedAt) {
		stamp = current.UpdatedAt.Add(time.Millisecond)
	}
	current.UpdatedAt = stamp
	_ = store.db.PutTask(ctx, current)
}

// reminderInstant is when a task should nudge. An explicit reminder wins.
// Otherwise a due time is used, pulled forward by lead.
func reminderInstant(task shared.Task, lead time.Duration) (time.Time, bool) {
	if task.Done() || task.Deleted() {
		return time.Time{}, false
	}
	if !task.RemindAt.IsZero() {
		return task.RemindAt, true
	}
	if task.DueAt.IsZero() {
		return time.Time{}, false
	}
	return task.DueAt.Add(-lead), true
}

// reminderBody is what a reminder says under the task's title.
func reminderBody(task shared.Task) string {
	var b strings.Builder
	b.WriteString("该去做了")
	if !task.DueAt.IsZero() {
		b.WriteString(" · 截止 ")
		b.WriteString(task.DueAt.In(time.Local).Format("1月2日 15:04"))
	}
	switch task.RemindRepeat {
	case shared.RepeatDaily:
		b.WriteString(" · 每天")
	case shared.RepeatWeekly:
		b.WriteString(" · 每周")
	}
	return b.String()
}
