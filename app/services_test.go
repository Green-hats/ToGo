package main

// This test drives the app's Go services the way the page does, with no
// window: it is the closest thing to the UI that runs in `go test`.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	syncpkg "togo/app/internal/sync"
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

func TestNormalizeServerURL(t *testing.T) {
	cases := []struct {
		in, out string
		bad     bool
	}{
		{in: "", out: ""},
		{in: "   ", out: ""},
		{in: "togo.example.com", out: "https://togo.example.com"},
		{in: "  HTTPS://Togo.Example.com/api/  ", out: "https://togo.example.com/api"},
		{in: "http://127.0.0.1:8080/", out: "http://127.0.0.1:8080"},
		{in: "https://example.com/togo/", out: "https://example.com/togo"},
		{in: "localhost:8080", out: "https://localhost:8080"},
		{in: "ftp://example.com", bad: true},
		{in: "http://", bad: true},
		{in: "https://", bad: true},
		{in: "javascript:alert(1)", bad: true},
		{in: "https://user:pass@example.com", bad: true},
		{in: "not a url", bad: true},
		{in: "https://example.com/my server", bad: true},
	}
	for _, tc := range cases {
		got, err := normalizeServerURL(tc.in)
		if tc.bad {
			if err == nil {
				t.Errorf("%q: expected an error, got %q", tc.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("%q: %v", tc.in, err)
			continue
		}
		if got != tc.out {
			t.Errorf("%q: got %q, want %q", tc.in, got, tc.out)
		}
	}
}

func TestChangingServerSignsOutAndKeepsLocalWork(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	if _, err := s.SaveSettings(Settings{Server: "https://a.example", SyncSeconds: 60, Locale: "zh-Hans"}); err != nil {
		t.Fatal(err)
	}
	if err := s.eng.SignIn(shared.Session{Token: "secret", User: shared.Account{ID: "u1", Email: "a@a.example"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.db.Set(syncpkg.CursorKey, "2026-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if err := s.db.Set(syncpkg.LastSyncKey, "2026-01-02T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(ctx, TaskInput{Title: "还没上传"}); err != nil {
		t.Fatal(err)
	}
	cleanAt := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)
	if err := s.db.PutCleanTask(ctx, shared.Task{
		ID: "clean", Title: "已同步", Status: shared.StatusOpen, CreatedAt: cleanAt, UpdatedAt: cleanAt,
	}); err != nil {
		t.Fatal(err)
	}

	// A trailing slash is the same cloud, so the session stays.
	if _, err := s.SaveSettings(Settings{Server: "https://a.example/", SyncSeconds: 60, Locale: "zh-Hans"}); err != nil {
		t.Fatal(err)
	}
	if !s.SignedIn() {
		t.Fatal("a trailing slash must not sign the device out")
	}
	if cursor, _ := s.db.Get(syncpkg.CursorKey); cursor == "" {
		t.Fatal("cursor was cleared for an unchanged server")
	}

	cfg, err := s.SaveSettings(Settings{Server: "b.example", SyncSeconds: 30, Locale: "zh-Hans"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server != "https://b.example" {
		t.Fatalf("server = %q", cfg.Server)
	}
	if s.SignedIn() {
		t.Fatal("still signed in after switching servers")
	}
	if s.eng.Client.URL() != "https://b.example" {
		t.Fatalf("client url = %q", s.eng.Client.URL())
	}
	if s.eng.Client.HasToken() {
		t.Fatal("in-memory token still set")
	}
	for _, key := range syncpkg.SessionMetaKeys() {
		if value, _ := s.db.Get(key); value != "" {
			t.Fatalf("%s = %q, session data survived the switch", key, value)
		}
	}
	dirty, err := s.db.DirtyTasks(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirty) != 1 || dirty[0].Title != "还没上传" {
		t.Fatalf("dirty = %+v", dirty)
	}
	got, err := s.db.Task(ctx, "clean")
	if err != nil || got.Title != "已同步" {
		t.Fatalf("clean task = %+v, %v", got, err)
	}
	for _, task := range dirty {
		if task.ID == "clean" {
			t.Fatal("a clean row was queued for the new server")
		}
	}

	// Saving the same address again keeps the new session.
	if err := s.eng.SignIn(shared.Session{Token: "new", User: shared.Account{ID: "u2", Email: "b@b.example"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveSettings(Settings{Server: "https://b.example", SyncSeconds: 30, Locale: "zh-Hans"}); err != nil {
		t.Fatal(err)
	}
	if !s.SignedIn() {
		t.Fatal("saving the same server signed the device out")
	}
	if email, _ := s.db.Get(syncpkg.EmailKey); email != "b@b.example" {
		t.Fatalf("email = %q", email)
	}

	if _, err := s.SaveSettings(Settings{Server: "ftp://evil.example", SyncSeconds: 30, Locale: "zh-Hans"}); err == nil {
		t.Fatal("expected a rejected address")
	}
	if got := s.GetSettings().Server; got != "https://b.example" {
		t.Fatalf("server after reject = %q", got)
	}
	if !s.SignedIn() {
		t.Fatal("an invalid address signed the device out")
	}
}

func TestSignInIgnoredAfterServerSwitch(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.SaveSettings(Settings{Server: "https://a.example", Locale: "zh-Hans"}); err != nil {
		t.Fatal(err)
	}
	base := s.eng.Client.URL()
	gen := s.eng.Generation()
	if _, err := s.SaveSettings(Settings{Server: "https://b.example", Locale: "zh-Hans"}); err != nil {
		t.Fatal(err)
	}
	err := s.eng.SignInOn(shared.Session{
		Token: "late", User: shared.Account{ID: "u", Email: "a@a.example"},
	}, gen, base)
	if !errors.Is(err, syncpkg.ErrServerChanged) {
		t.Fatalf("err = %v", err)
	}
	if s.SignedIn() {
		t.Fatal("a sign-in that raced the switch was stored")
	}
	if s.eng.Client.URL() != "https://b.example" {
		t.Fatalf("url = %q", s.eng.Client.URL())
	}
}

func TestTestServerUsesHealth(t *testing.T) {
	var gotPath string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(shared.Health{OK: true, Version: "9", AI: true, ASR: false, Time: time.Now().UTC()})
	}))
	defer api.Close()

	s := newTestStore(t)
	cloud := &Cloud{store: s}
	health, err := cloud.TestServer(context.Background(), api.URL+"/")
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/healthz" {
		t.Fatalf("path = %q", gotPath)
	}
	if !health.OK || health.Version != "9" || !health.AI || health.ASR {
		t.Fatalf("health = %+v", health)
	}
	if _, err := cloud.TestServer(context.Background(), "   "); err == nil {
		t.Fatal("an empty address should fail")
	}
	if _, err := cloud.TestServer(context.Background(), "ftp://nope.example"); err == nil {
		t.Fatal("ftp should fail before any request")
	}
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
