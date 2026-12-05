package main

// This test drives the app's Go services the way the page does, with no
// window: it is the closest thing to the UI that runs in `go test`.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"togo/shared"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	dir := t.TempDir()
	s, err := newStore(filepath.Join(dir, "togo.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.db.Close() })
	return s
}

func TestServicesFlow(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)

	// Create.
	view, err := s.Create(ctx, TaskInput{Title: "交周报", Priority: ptr(3), Tags: []string{"工作"}})
	if err != nil {
		t.Fatal(err)
	}
	if view.ID == "" || view.Title != "交周报" || view.Priority != 3 {
		t.Fatalf("view = %+v", view)
	}
	if view.PriorityLabel != "高" {
		t.Fatalf("label = %q", view.PriorityLabel)
	}

	// Parse, then create from the draft.
	result, err := s.Parse(ctx, "明天下午三点跟张总开会 #工作")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Drafts) != 1 {
		t.Fatalf("drafts = %+v", result.Drafts)
	}
	drafts, err := s.CreateDrafts(ctx, result.Drafts, []shared.MemoryCandidate{
		{Kind: shared.MemoryPreference, Text: "会议提前十分钟提醒", Tags: []string{"会议"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(drafts) != 1 {
		t.Fatalf("created = %+v", drafts)
	}

	tasks, err := s.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 2 {
		t.Fatalf("tasks = %d", len(tasks))
	}

	// Toggle, status, edit, delete, restore.
	if _, err := s.Toggle(ctx, view.ID); err != nil {
		t.Fatal(err)
	}
	task := findTask(t, s, view.ID)
	if task.Status != "done" || task.DoneAt == "" {
		t.Fatalf("after toggle: %+v", task)
	}
	if _, err := s.SetStatus(ctx, view.ID, "doing"); err != nil {
		t.Fatal(err)
	}
	if task = findTask(t, s, view.ID); task.Status != "doing" || task.DoneAt != "" {
		t.Fatalf("after status: %+v", task)
	}

	due := "2026-06-01T09:30"
	updated, err := s.Update(ctx, TaskInput{ID: view.ID, Title: "交周报（新版）", DueAt: &due, List: "工作"})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Title != "交周报（新版）" || updated.DueAt == "" || updated.List != "工作" {
		t.Fatalf("updated = %+v", updated)
	}

	if err := s.Delete(ctx, view.ID); err != nil {
		t.Fatal(err)
	}
	tasks, _ = s.List(ctx)
	if len(tasks) != 1 {
		t.Fatalf("after delete = %d", len(tasks))
	}
	if err := s.Restore(ctx, view.ID); err != nil {
		t.Fatal(err)
	}
	tasks, _ = s.List(ctx)
	if len(tasks) != 2 {
		t.Fatalf("after restore = %d", len(tasks))
	}

	// Memories.
	memories, err := s.Memories(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(memories) != 1 || memories[0].Kind != "preference" {
		t.Fatalf("memories = %+v", memories)
	}
	saved, err := s.SaveMemory(ctx, MemoryInput{Kind: "instruction", Text: "周末不安排工作", Tags: []string{"周末"}, Pinned: true})
	if err != nil {
		t.Fatal(err)
	}
	if !saved.Pinned {
		t.Fatalf("saved = %+v", saved)
	}
	if err := s.DeleteMemory(ctx, saved.ID); err != nil {
		t.Fatal(err)
	}
	memories, _ = s.Memories(ctx)
	if len(memories) != 1 {
		t.Fatalf("after delete = %+v", memories)
	}

	// Settings.
	cfg, err := s.SaveSettings(Settings{Server: "togo.example.com", SyncSeconds: 30, Locale: "zh-Hans"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server != "https://togo.example.com" {
		t.Fatalf("server = %q", cfg.Server)
	}
}

func TestParseOfflineUsesRules(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	result, err := s.Parse(ctx, "紧急 买牛奶 @家里")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Drafts) == 0 {
		t.Fatal("no drafts")
	}
	draft := result.Drafts[0]
	if draft.Title != "买牛奶" {
		t.Fatalf("title = %q", draft.Title)
	}
	if draft.Priority != shared.PriorityHigh {
		t.Fatalf("priority = %d", draft.Priority)
	}
	if draft.List != "家里" {
		t.Fatalf("list = %q", draft.List)
	}
}

func TestCreateRejectsEmptyTitle(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.Create(context.Background(), TaskInput{Title: "   "}); err == nil {
		t.Fatal("expected an error")
	}
}

func TestVoiceNeedsSignIn(t *testing.T) {
	s := newTestStore(t)
	if s.SignedIn() {
		t.Fatal("a fresh store is not signed in")
	}
	v := &Voice{store: s}
	if v.Available(context.Background()) {
		t.Fatal("voice should need a signed-in device")
	}
}

func TestSettingsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "togo.db")
	s, err := newStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveSettings(Settings{Server: "https://x.example", SyncSeconds: 15, DefaultList: "工作", ReminderMinutes: 5}); err != nil {
		t.Fatal(err)
	}
	s.db.Close()

	again, err := newStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer again.db.Close()
	cfg := again.GetSettings()
	if cfg.Server != "https://x.example" || cfg.SyncSeconds != 15 || cfg.DefaultList != "工作" || cfg.ReminderMinutes != 5 {
		t.Fatalf("settings = %+v", cfg)
	}
}

func TestTaskViewJSONIsFlat(t *testing.T) {
	// The page reads task fields at the top level, which is what TaskView has
	// to keep as the struct changes.
	s := newTestStore(t)
	view, err := s.Create(context.Background(), TaskInput{Title: "x", Tags: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"id", "title", "status", "priority", "createdAt", "updatedAt", "overdue"} {
		if _, ok := decoded[key]; !ok {
			t.Fatalf("TaskView JSON misses %q: %s", key, raw)
		}
	}
}

func ptr[T any](v T) *T { return &v }

func findTask(t *testing.T, s *Store, id string) TaskView {
	t.Helper()
	tasks, err := s.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range tasks {
		if task.ID == id {
			return task
		}
	}
	t.Fatalf("task %q not found", id)
	return TaskView{}
}

func TestMain(m *testing.M) {
	// The tests must not touch the installed app's data.
	dir, err := os.MkdirTemp("", "togo-test")
	if err == nil {
		os.Setenv("TOGO_DATA_DIR", dir)
		defer os.RemoveAll(dir)
	}
	_ = time.Now
	os.Exit(m.Run())
}
