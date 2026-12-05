package store

import (
	"context"
	"testing"
	"time"

	"togo/shared"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// createUser stores an account, which the tables that reference users need.
func createUser(t *testing.T, s *Store, id string) {
	t.Helper()
	if err := s.CreateUser(context.Background(), User{
		ID: id, Email: id + "@example.com", PasswordHash: "h", CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
}

func TestUsersAndTokens(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	user := User{ID: "u1", Email: "Ada@Example.com", Name: "Ada", PasswordHash: "h", CreatedAt: now}
	if err := s.CreateUser(ctx, user); err != nil {
		t.Fatal(err)
	}
	got, err := s.UserByEmail(ctx, "ada@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "u1" || got.Name != "Ada" || !got.CreatedAt.Equal(now) {
		t.Fatalf("user = %+v", got)
	}
	if err := s.CreateUser(ctx, user); err == nil {
		t.Fatal("duplicate email should fail")
	}
	if n, err := s.CountUsers(ctx); err != nil || n != 1 {
		t.Fatalf("count = %d, %v", n, err)
	}

	if err := s.CreateToken(ctx, Token{Hash: "digest", UserID: "u1", Device: "mac", Created: now}); err != nil {
		t.Fatal(err)
	}
	who, err := s.TokenUser(ctx, "digest")
	if err != nil {
		t.Fatal(err)
	}
	if who.ID != "u1" {
		t.Fatalf("token user = %+v", who)
	}
	if _, err := s.TokenUser(ctx, "other"); err != ErrNoRows {
		t.Fatalf("unknown token: %v", err)
	}
	if err := s.DeleteToken(ctx, "digest"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TokenUser(ctx, "digest"); err != ErrNoRows {
		t.Fatalf("deleted token: %v", err)
	}
}

func TestTaskUpsertKeepsNewest(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	createUser(t, s, "u1")
	base := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

	older := shared.Task{
		ID: "t1", Title: "older", Status: shared.StatusOpen, Priority: shared.PriorityLow,
		Tags: []string{"a", "b"}, CreatedAt: base, UpdatedAt: base,
	}
	applied, err := s.UpsertTask(ctx, "u1", older)
	if err != nil || !applied {
		t.Fatalf("first insert: %v %v", applied, err)
	}

	newer := older
	newer.Title = "newer"
	newer.Status = shared.StatusDone
	newer.DoneAt = base.Add(time.Hour)
	newer.UpdatedAt = base.Add(2 * time.Hour)
	applied, err = s.UpsertTask(ctx, "u1", newer)
	if err != nil || !applied {
		t.Fatalf("newer insert: %v %v", applied, err)
	}

	// A server write replaces the row and moves the revision. The client's
	// clock is not consulted; a stale client push is ApplyClientTask.
	stale := older
	stale.Title = "stale"
	stale.BaseRev = 1
	stale.Fields = []string{shared.FieldTitle}
	stored, appliedClient, merged, err := s.ApplyClientTask(ctx, "u1", stale)
	if err != nil {
		t.Fatal(err)
	}
	if appliedClient || merged || stored.Title == "stale" {
		t.Fatalf("stale client push = applied %v merged %v title %q", appliedClient, merged, stored.Title)
	}

	got, err := s.TaskByID(ctx, "u1", "t1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "newer" || got.Status != shared.StatusDone {
		t.Fatalf("task = %+v", got)
	}
	if len(got.Tags) != 2 || got.Tags[0] != "a" {
		t.Fatalf("tags = %v", got.Tags)
	}
	if !got.DoneAt.Equal(base.Add(time.Hour)) {
		t.Fatalf("done = %v", got.DoneAt)
	}

	// Tombstones travel like any other change.
	deleted := newer
	deleted.DeletedAt = base.Add(3 * time.Hour)
	deleted.UpdatedAt = base.Add(3 * time.Hour)
	if applied, err := s.UpsertTask(ctx, "u1", deleted); err != nil || !applied {
		t.Fatalf("tombstone: %v %v", applied, err)
	}
	got, err = s.TaskByID(ctx, "u1", "t1")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Deleted() {
		t.Fatal("task should be a tombstone")
	}
}

func TestTasksSince(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	createUser(t, s, "u1")
	createUser(t, s, "u2")
	base := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	for i, id := range []string{"a", "b", "c"} {
		task := shared.Task{ID: id, Title: id, Status: shared.StatusOpen, CreatedAt: base, UpdatedAt: base.Add(time.Duration(i) * time.Minute)}
		if _, err := s.UpsertTask(ctx, "u1", task); err != nil {
			t.Fatal(err)
		}
	}
	// Another user's task stays out.
	other := shared.Task{ID: "a", Title: "other", CreatedAt: base, UpdatedAt: base}
	if _, err := s.UpsertTask(ctx, "u2", other); err != nil {
		t.Fatal(err)
	}

	all, err := s.TasksSince(ctx, "u1", time.Time{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("all = %d", len(all))
	}
	if all[0].ID != "a" || all[2].ID != "c" {
		t.Fatalf("order = %v", []string{all[0].ID, all[1].ID, all[2].ID})
	}

	some, _, _, _, err := s.ChangesSince(ctx, "u1", all[0].Rev, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(some) != 2 || some[0].ID != "b" {
		t.Fatalf("since = %+v", some)
	}

	page, _, _, _, err := s.ChangesSince(ctx, "u1", 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(page) != 2 {
		t.Fatalf("page = %d", len(page))
	}
}

func TestMemories(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	createUser(t, s, "u1")
	base := time.Date(2026, 7, 8, 9, 10, 11, 0, time.UTC)
	m := shared.Memory{ID: "m1", Kind: shared.MemoryPreference, Text: "上午十点提醒", Tags: []string{"工作"}, Pinned: true, CreatedAt: base, UpdatedAt: base}
	if applied, err := s.UpsertMemory(ctx, "u1", m); err != nil || !applied {
		t.Fatalf("insert: %v %v", applied, err)
	}
	list, err := s.MemoriesSince(ctx, "u1", time.Time{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || !list[0].Pinned || list[0].Kind != shared.MemoryPreference {
		t.Fatalf("memories = %+v", list)
	}

	m.Text = "下午三点提醒"
	m.UpdatedAt = base.Add(time.Hour)
	if applied, err := s.UpsertMemory(ctx, "u1", m); err != nil || !applied {
		t.Fatalf("update: %v %v", applied, err)
	}
	got, err := s.MemoriesSince(ctx, "u1", time.Time{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Text != "下午三点提醒" || got[0].Rev == 0 {
		t.Fatalf("memories = %+v", got)
	}
	stale := m
	stale.Text = "stale"
	stale.BaseRev = 1
	stale.Fields = []string{shared.FieldText}
	if _, applied, _, err := s.ApplyClientMemory(ctx, "u1", stale); err != nil || applied {
		t.Fatalf("stale client push should lose: applied %v %v", applied, err)
	}
}

func TestUsage(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	createUser(t, s, "u1")
	n, err := s.Usage(ctx, "u1", "2026-01-01", "ai")
	if err != nil || n != 0 {
		t.Fatalf("usage = %d, %v", n, err)
	}
	for i := 1; i <= 3; i++ {
		n, err = s.BumpUsage(ctx, "u1", "2026-01-01", "ai")
		if err != nil {
			t.Fatal(err)
		}
		if n != i {
			t.Fatalf("bump = %d, want %d", n, i)
		}
	}
	if n, _ := s.Usage(ctx, "u1", "2026-01-02", "ai"); n != 0 {
		t.Fatalf("another day = %d", n)
	}
}
