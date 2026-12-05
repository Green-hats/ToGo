package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"togo/shared"
)

func TestRevisionClockSkewAndFieldMerge(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	createUser(t, s, "u")
	// The creating device's clock is years ahead. That must not become the version.
	created := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
	task := shared.Task{
		ID: "t", Title: "买牛奶", Status: shared.StatusOpen, CreatedAt: created, UpdatedAt: created,
	}
	stored, applied, merged, err := s.ApplyClientTask(ctx, "u", task)
	if err != nil || !applied || merged || stored.Rev == 0 {
		t.Fatalf("create = %+v applied %v merged %v err %v", stored, applied, merged, err)
	}
	if !stored.UpdatedAt.Before(created) {
		t.Fatalf("server kept the client's clock: %v", stored.UpdatedAt)
	}
	base := stored.Rev

	// Device A, still in 2099, renames the task from that revision.
	renamed := stored
	renamed.Title = "买面包"
	renamed.UpdatedAt = created.Add(time.Hour)
	renamed.BaseRev = base
	renamed.Fields = []string{shared.FieldTitle}
	renamed, applied, merged, err = s.ApplyClientTask(ctx, "u", renamed)
	if err != nil || !applied || merged || renamed.Title != "买面包" {
		t.Fatalf("rename = %+v applied %v %v", renamed, applied, err)
	}

	// Device B's clock is in the past. It completes the task from the same base.
	// Completion and the rename are different fields, so both survive.
	done := stored
	done.Status = shared.StatusDone
	done.DoneAt = time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	done.UpdatedAt = done.DoneAt
	done.BaseRev = base
	done.Fields = []string{shared.FieldStatus, shared.FieldDoneAt}
	done, applied, merged, err = s.ApplyClientTask(ctx, "u", done)
	if err != nil || !applied || !merged {
		t.Fatalf("complete = applied %v merged %v err %v", applied, merged, err)
	}
	if done.Title != "买面包" || done.Status != shared.StatusDone || done.DoneAt.IsZero() {
		t.Fatalf("merged = %+v", done)
	}

	// A whole-row push with a future clock and a stale base is refused.
	clobber := done
	clobber.Title = "被覆盖"
	clobber.UpdatedAt = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
	clobber.BaseRev = base
	clobber.Fields = nil
	kept, applied, _, err := s.ApplyClientTask(ctx, "u", clobber)
	if err != nil || applied || kept.Title != "买面包" {
		t.Fatalf("clobber applied %v title %q err %v", applied, kept.Title, err)
	}
}

func TestRevisionTelegramDoesNotClobberTitle(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	createUser(t, s, "u")
	now := time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC)
	task := shared.Task{ID: "t", Title: "交周报", Status: shared.StatusOpen, CreatedAt: now, UpdatedAt: now}
	stored, _, _, err := s.ApplyClientTask(ctx, "u", task)
	if err != nil {
		t.Fatal(err)
	}
	// The bot completes the task the way markDone does: only status and doneAt.
	stored.Status = shared.StatusDone
	stored.DoneAt = now
	if _, err := s.WriteTask(ctx, "u", stored, []string{shared.FieldStatus, shared.FieldDoneAt}); err != nil {
		t.Fatal(err)
	}
	// The device had renamed it offline from the original revision.
	offline := task
	offline.Title = "交周报（改过）"
	offline.BaseRev = stored.Rev
	offline.Fields = []string{shared.FieldTitle}
	merged, applied, wasMerge, err := s.ApplyClientTask(ctx, "u", offline)
	if err != nil || !applied || !wasMerge {
		t.Fatalf("offline rename applied %v merged %v err %v", applied, wasMerge, err)
	}
	if merged.Title != "交周报（改过）" || merged.Status != shared.StatusDone {
		t.Fatalf("task = %+v", merged)
	}
}

func TestRevisionDeleteIsNotResurrected(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	createUser(t, s, "u")
	now := time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC)
	task := shared.Task{ID: "t", Title: "买牛奶", Status: shared.StatusOpen, CreatedAt: now, UpdatedAt: now}
	stored, _, _, err := s.ApplyClientTask(ctx, "u", task)
	if err != nil {
		t.Fatal(err)
	}
	base := stored.Rev
	stored.DeletedAt = now
	stored.Fields = []string{shared.FieldDeleted}
	stored.BaseRev = base
	tomb, applied, _, err := s.ApplyClientTask(ctx, "u", stored)
	if err != nil || !applied || !tomb.Deleted() {
		t.Fatalf("delete = %+v %v %v", tomb, applied, err)
	}
	// A device that still has the live row tries to rename it.
	stale := task
	stale.Title = "还在"
	stale.BaseRev = base
	stale.Fields = []string{shared.FieldTitle}
	kept, applied, _, err := s.ApplyClientTask(ctx, "u", stale)
	if err != nil || applied || !kept.Deleted() {
		t.Fatalf("stale edit resurrected the task: applied %v %+v %v", applied, kept, err)
	}
	// The tombstone is still in a pull.
	tasks, _, _, cursor, err := s.ChangesSince(ctx, "u", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || !tasks[0].Deleted() || cursor == 0 {
		t.Fatalf("pull = %+v cursor %d", tasks, cursor)
	}
}

func TestRevisionOfflineEditMerges(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	createUser(t, s, "u")
	now := time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC)
	task := shared.Task{ID: "t", Title: "买牛奶", Notes: "", Status: shared.StatusOpen, CreatedAt: now, UpdatedAt: now}
	stored, _, _, err := s.ApplyClientTask(ctx, "u", task)
	if err != nil {
		t.Fatal(err)
	}
	// While this device is offline, another device adds a note.
	noted := stored
	noted.Notes = "全脂"
	noted.BaseRev = stored.Rev
	noted.Fields = []string{shared.FieldNotes}
	if _, _, _, err := s.ApplyClientTask(ctx, "u", noted); err != nil {
		t.Fatal(err)
	}
	// The offline device changes the title from the revision it had.
	offline := task
	offline.Title = "买燕麦奶"
	offline.BaseRev = stored.Rev
	offline.Fields = []string{shared.FieldTitle}
	got, applied, merged, err := s.ApplyClientTask(ctx, "u", offline)
	if err != nil || !applied || !merged {
		t.Fatalf("offline = applied %v merged %v err %v", applied, merged, err)
	}
	if got.Title != "买燕麦奶" || got.Notes != "全脂" {
		t.Fatalf("task = %+v", got)
	}
}

func TestMigrateExistingRowsGetRevisions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	schema := `
CREATE TABLE users (
	id TEXT PRIMARY KEY,
	email TEXT NOT NULL UNIQUE,
	name TEXT NOT NULL DEFAULT '',
	password_hash TEXT NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE TABLE tasks (
	user_id TEXT NOT NULL,
	id TEXT NOT NULL,
	title TEXT NOT NULL,
	notes TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'open',
	priority INTEGER NOT NULL DEFAULT 0,
	due_at INTEGER NOT NULL DEFAULT 0,
	remind_at INTEGER NOT NULL DEFAULT 0,
	remind_repeat TEXT NOT NULL DEFAULT '',
	remind_resume_at INTEGER NOT NULL DEFAULT 0,
	tags TEXT NOT NULL DEFAULT '',
	list TEXT NOT NULL DEFAULT '',
	done_at INTEGER NOT NULL DEFAULT 0,
	source TEXT NOT NULL DEFAULT 'manual',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	deleted_at INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (user_id, id)
);
CREATE TABLE memories (
	user_id TEXT NOT NULL,
	id TEXT NOT NULL,
	kind TEXT NOT NULL DEFAULT 'fact',
	text TEXT NOT NULL,
	tags TEXT NOT NULL DEFAULT '',
	pinned INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	deleted_at INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (user_id, id)
);
`
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC).UnixMilli()
	if _, err := db.Exec(`INSERT INTO users (id, email, name, password_hash, created_at) VALUES ('u', 'a@b.c', '', 'h', ?)`, base); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO tasks (user_id, id, title, created_at, updated_at) VALUES ('u', 'old', '旧任务', ?, ?)`, base, base); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO tasks (user_id, id, title, created_at, updated_at, deleted_at) VALUES ('u', 'gone', '删了', ?, ?, ?)`, base, base+1000, base+1000); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	live, err := s.TaskByID(context.Background(), "u", "old")
	if err != nil {
		t.Fatal(err)
	}
	gone, err := s.TaskByID(context.Background(), "u", "gone")
	if err != nil {
		t.Fatal(err)
	}
	if live.Rev == 0 || gone.Rev == 0 || live.Rev == gone.Rev {
		t.Fatalf("revs = %d %d", live.Rev, gone.Rev)
	}
	if gone.Rev < live.Rev {
		t.Fatalf("older row got the higher rev: live %d gone %d", live.Rev, gone.Rev)
	}
	if !gone.Deleted() {
		t.Fatal("tombstone was dropped")
	}
	// A stale whole-row push cannot overwrite the migrated row.
	stale := live
	stale.Title = "被盖掉"
	stale.BaseRev = 0
	kept, applied, _, err := s.ApplyClientTask(context.Background(), "u", stale)
	if err != nil || applied || kept.Title != "旧任务" {
		t.Fatalf("migrated row overwritten: applied %v %+v %v", applied, kept, err)
	}
}
