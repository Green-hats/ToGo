package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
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

// installReminders shows a system notification when a task comes due.
//
// The check runs every 30 seconds rather than scheduling a timer per task,
// which keeps it correct when the list changes under it: a task moved, deleted
// or completed stops reminding without anything to cancel.
func installReminders(store *Store, window *mygo.Window) {
	if !mygo.NotificationsSupported() {
		slog.Info("notifications are not available here: reminders stay in the app")
		return
	}
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		// notified remembers the version of a task that was announced, so
		// that an edit reminds again but a steady task does not.
		notified := map[string]time.Time{}
		for range ticker.C {
			tasks, err := store.db.Tasks(mustContext())
			if err != nil {
				continue
			}
			now := time.Now()
			for _, task := range tasks {
				if task.Done() || task.Deleted() {
					continue
				}
				at := task.RemindAt
				if at.IsZero() {
					at = task.DueAt
				}
				if at.IsZero() || at.After(now) {
					continue
				}
				// A notification is worth showing for a while after the time
				// passed, and only once per version.
				if now.Sub(at) > 6*time.Hour {
					continue
				}
				if seen, ok := notified[task.ID]; ok && seen.Equal(task.UpdatedAt) {
					continue
				}
				notified[task.ID] = task.UpdatedAt
				n := mygo.NewNotification(mygo.NotificationOptions{
					ID:    "task:" + task.ID,
					Title: task.Title,
					Body:  reminderBody(task),
				})
				id := task.ID
				n.OnClick(func() {
					if window != nil {
						window.Show()
						window.Focus()
					}
					ShowView.Broadcast("list")
					_ = id
					n.Close()
				})
				if err := n.Show(); err != nil {
					slog.Debug("notification", "err", err)
					notified[task.ID] = time.Time{} // try again next tick
				}
			}
		}
	}()
}

// reminderBody is what a reminder says under the task's title.
func reminderBody(task shared.Task) string {
	if task.Notes != "" {
		return task.Notes
	}
	if !task.DueAt.IsZero() {
		return "到时间了 · " + task.DueAt.Format("15:04")
	}
	return "到时间了"
}
