package remind

import (
	"context"
	"errors"
	"testing"
	"time"

	"togo/server/store"
	"togo/shared"
)

type capture struct {
	err   error
	calls []Message
	chats []int64
}

func (c *capture) Send(_ context.Context, chatID int64, msg Message) error {
	if c.err != nil {
		err := c.err
		c.err = nil
		return err
	}
	c.calls = append(c.calls, msg)
	c.chats = append(c.chats, chatID)
	return nil
}

func newDB(t *testing.T) *store.Store {
	t.Helper()
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func user(t *testing.T, db *store.Store, id, tz string) {
	t.Helper()
	if err := db.CreateUser(context.Background(), store.User{
		ID: id, Email: id + "@example.com", PasswordHash: "h", CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if tz != "" {
		if err := db.SetUserTZ(context.Background(), id, tz); err != nil {
			t.Fatal(err)
		}
	}
}

func put(t *testing.T, db *store.Store, userID string, task shared.Task) {
	t.Helper()
	if _, err := db.UpsertTask(context.Background(), userID, task); err != nil {
		t.Fatal(err)
	}
}

func TestSchedulerFiresOnceAcrossRestart(t *testing.T) {
	db := newDB(t)
	user(t, db, "u", "Asia/Shanghai")
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Skip("no tz database")
	}
	// 15:00 in Shanghai is 07:00 UTC.
	due := time.Date(2026, 3, 4, 15, 0, 0, 0, loc)
	now := due.Add(time.Minute)
	put(t, db, "u", shared.Task{
		ID: "t1", Title: "交作业", Status: shared.StatusOpen,
		DueAt: due, RemindAt: due, CreatedAt: due, UpdatedAt: due,
	})
	if _, err := db.RedeemTelegramCode(context.Background(), mustCode(t, db, "u", now), 42, "ada", now); err != nil {
		t.Fatal(err)
	}

	sent := &capture{}
	sched := &Scheduler{Store: db, Send: sent, Now: func() time.Time { return now }}
	sched.Tick(context.Background())
	sched.Tick(context.Background())
	if len(sent.calls) != 1 {
		t.Fatalf("sends = %d, want 1", len(sent.calls))
	}
	if sent.chats[0] != 42 || !contains(sent.calls[0].Text, "交作业") || !contains(sent.calls[0].Text, "截止") {
		t.Fatalf("message = %#v chat %d", sent.calls[0], sent.chats[0])
	}
	if len(sent.calls[0].Rows) != 1 || sent.calls[0].Rows[0][0].Data != "done:t1" {
		t.Fatalf("buttons = %#v", sent.calls[0].Rows)
	}

	// A new process, same database, must not send the occurrence again.
	again := &Scheduler{Store: db, Send: sent, Now: func() time.Time { return now }}
	again.Tick(context.Background())
	if len(sent.calls) != 1 {
		t.Fatalf("sends after restart = %d, want 1", len(sent.calls))
	}
}

func TestSchedulerSkipsDoneAndDeleted(t *testing.T) {
	db := newDB(t)
	user(t, db, "u", "UTC")
	now := time.Date(2026, 3, 4, 9, 0, 0, 0, time.UTC)
	past := now.Add(-time.Minute)
	put(t, db, "u", shared.Task{ID: "done", Title: "完成的", Status: shared.StatusDone, RemindAt: past, CreatedAt: past, UpdatedAt: past})
	put(t, db, "u", shared.Task{ID: "gone", Title: "删掉的", Status: shared.StatusOpen, RemindAt: past, DeletedAt: past, CreatedAt: past, UpdatedAt: past})
	if _, err := db.RedeemTelegramCode(context.Background(), mustCode(t, db, "u", now), 7, "", now); err != nil {
		t.Fatal(err)
	}
	sent := &capture{}
	(&Scheduler{Store: db, Send: sent, Now: func() time.Time { return now }}).Tick(context.Background())
	if len(sent.calls) != 0 {
		t.Fatalf("sends = %d, want 0", len(sent.calls))
	}
}

func TestSchedulerAdvancesDailyInUserZone(t *testing.T) {
	db := newDB(t)
	user(t, db, "u", "Asia/Shanghai")
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Skip("no tz database")
	}
	due := time.Date(2026, 3, 4, 9, 0, 0, 0, loc)
	now := due.Add(time.Minute)
	put(t, db, "u", shared.Task{
		ID: "d", Title: "喝水", Status: shared.StatusOpen,
		RemindAt: due, RemindRepeat: shared.RepeatDaily, CreatedAt: due, UpdatedAt: due,
	})
	(&Scheduler{Store: db, Now: func() time.Time { return now }}).Tick(context.Background())
	got, err := db.TaskByID(context.Background(), "u", "d")
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 3, 5, 9, 0, 0, 0, loc)
	if !got.RemindAt.Equal(want) {
		t.Fatalf("next = %s, want %s", got.RemindAt.In(loc), want)
	}
	// No chat: nothing was sent, and the occurrence is still handled.
	(&Scheduler{Store: db, Send: &capture{}, Now: func() time.Time { return now }}).Tick(context.Background())
	got, _ = db.TaskByID(context.Background(), "u", "d")
	if !got.RemindAt.Equal(want) {
		t.Fatalf("second tick moved the reminder to %s", got.RemindAt.In(loc))
	}
}

func TestSchedulerRetriesFailedSend(t *testing.T) {
	db := newDB(t)
	user(t, db, "u", "UTC")
	now := time.Date(2026, 3, 4, 9, 0, 0, 0, time.UTC)
	past := now.Add(-time.Minute)
	put(t, db, "u", shared.Task{ID: "t", Title: "买牛奶", Status: shared.StatusOpen, RemindAt: past, CreatedAt: past, UpdatedAt: past})
	if _, err := db.RedeemTelegramCode(context.Background(), mustCode(t, db, "u", now), 9, "", now); err != nil {
		t.Fatal(err)
	}
	sent := &capture{err: errors.New("timeout")}
	sched := &Scheduler{Store: db, Send: sent, Now: func() time.Time { return now }}
	sched.Tick(context.Background())
	if len(sent.calls) != 0 {
		t.Fatal("a failed send should not count")
	}
	sched.Tick(context.Background())
	if len(sent.calls) != 1 {
		t.Fatalf("retry sends = %d", len(sent.calls))
	}
	sched.Tick(context.Background())
	if len(sent.calls) != 1 {
		t.Fatalf("sends after success = %d", len(sent.calls))
	}
}

func TestSnoozeKeepsDailyClock(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Skip("no tz database")
	}
	due := time.Date(2026, 3, 4, 9, 0, 0, 0, loc)
	now := due.Add(time.Minute)
	next, resume := PlanSnooze(due, time.Time{}, shared.RepeatDaily, now, loc)
	if !next.Equal(now.Add(SnoozeFor)) {
		t.Fatalf("snooze = %s", next)
	}
	wantResume := time.Date(2026, 3, 5, 9, 0, 0, 0, loc)
	if !resume.Equal(wantResume) {
		t.Fatalf("resume = %s, want %s", resume.In(loc), wantResume)
	}

	db := newDB(t)
	user(t, db, "u", "Asia/Shanghai")
	put(t, db, "u", shared.Task{
		ID: "d", Title: "喝水", Status: shared.StatusOpen,
		RemindAt: due, RemindRepeat: shared.RepeatDaily, CreatedAt: due, UpdatedAt: due,
	})
	if err := db.SnoozeReminder(context.Background(), "u", "d", next, resume, now); err != nil {
		t.Fatal(err)
	}
	fired := next.Add(time.Minute)
	(&Scheduler{Store: db, Now: func() time.Time { return fired }}).Tick(context.Background())
	got, err := db.TaskByID(context.Background(), "u", "d")
	if err != nil {
		t.Fatal(err)
	}
	if !got.RemindAt.Equal(wantResume) {
		t.Fatalf("after snooze fired, next = %s, want %s", got.RemindAt.In(loc), wantResume)
	}
}

func mustCode(t *testing.T, db *store.Store, userID string, now time.Time) string {
	t.Helper()
	code := "code-" + userID
	if err := db.CreateTelegramCode(context.Background(), userID, code, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	return code
}

func contains(s, part string) bool {
	return len(s) >= len(part) && (s == part || len(part) == 0 || (len(s) > 0 && (func() bool {
		for i := 0; i+len(part) <= len(s); i++ {
			if s[i:i+len(part)] == part {
				return true
			}
		}
		return false
	})()))
}
