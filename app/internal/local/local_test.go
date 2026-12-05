package local

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"togo/shared"
)

func openDB(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestTaskRoundTrip(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	now := time.Date(2026, 3, 4, 9, 0, 0, 0, time.UTC)
	task := shared.Task{
		ID: "t1", Title: "交周报", Notes: "给张总", Status: shared.StatusDoing, Priority: shared.PriorityHigh,
		DueAt: now.Add(24 * time.Hour), Tags: []string{"工作", "周报"}, List: "工作",
		Source: shared.SourceAI, CreatedAt: now, UpdatedAt: now,
	}
	if err := db.PutTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	got, err := db.Task(ctx, "t1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != task.Title || got.Status != task.Status || got.Priority != task.Priority {
		t.Fatalf("got = %+v", got)
	}
	if len(got.Tags) != 2 || got.Tags[0] != "工作" {
		t.Fatalf("tags = %v", got.Tags)
	}
	if !got.DueAt.Equal(task.DueAt) {
		t.Fatalf("due = %v", got.DueAt)
	}
	if got.Source != shared.SourceAI {
		t.Fatalf("source = %q", got.Source)
	}
}

func TestDirtyTracking(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	now := time.Now().UTC()

	if err := db.PutTask(ctx, shared.Task{ID: "a", Title: "a", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := db.PutMemory(ctx, shared.Memory{ID: "m", Text: "记住", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if dirty, err := db.DirtyTasks(ctx, 10); err != nil || len(dirty) != 1 {
		t.Fatalf("dirty tasks = %d, %v", len(dirty), err)
	}
	if dirty, err := db.DirtyMemories(ctx, 10); err != nil || len(dirty) != 1 {
		t.Fatalf("dirty memories = %d, %v", len(dirty), err)
	}

	if err := db.MarkTasksClean(ctx, []string{"a"}, now); err != nil {
		t.Fatal(err)
	}
	if err := db.MarkMemoriesClean(ctx, []string{"m"}, now); err != nil {
		t.Fatal(err)
	}
	if dirty, _ := db.DirtyTasks(ctx, 10); len(dirty) != 0 {
		t.Fatalf("dirty tasks = %d", len(dirty))
	}
	if dirty, _ := db.DirtyMemories(ctx, 10); len(dirty) != 0 {
		t.Fatalf("dirty memories = %d", len(dirty))
	}
}

func TestCleanWriteDoesNotResurrectOlderRow(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	now := time.Now().UTC()

	// A local create the cloud has not accepted yet. A pull must not erase it,
	// whatever the two clocks say.
	local := shared.Task{ID: "a", Title: "本地新标题", CreatedAt: now, UpdatedAt: now.Add(time.Hour)}
	if err := db.PutTask(ctx, local); err != nil {
		t.Fatal(err)
	}
	cloudTask := shared.Task{ID: "a", Title: "云端旧标题", CreatedAt: now, UpdatedAt: now, Rev: 1}
	if err := db.PutCleanTask(ctx, cloudTask); err != nil {
		t.Fatal(err)
	}
	got, err := db.Task(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "本地新标题" {
		t.Fatalf("title = %q, the local edit should win", got.Title)
	}
}

func TestCleanWriteAdoptsNewerRow(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	if err := db.PutTask(ctx, shared.Task{ID: "a", Title: "旧", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := db.MarkTasksClean(ctx, []string{"a"}, now); err != nil {
		t.Fatal(err)
	}
	newer := shared.Task{ID: "a", Title: "云端的更新", CreatedAt: now, UpdatedAt: now.Add(time.Hour), Rev: 2}
	if err := db.PutCleanTask(ctx, newer); err != nil {
		t.Fatal(err)
	}
	got, err := db.Task(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "云端的更新" {
		t.Fatalf("title = %q", got.Title)
	}
	// The adopted version is the cloud's, so it is not pushed back.
	if dirty, _ := db.DirtyTasks(ctx, 10); len(dirty) != 0 {
		t.Fatalf("dirty = %d", len(dirty))
	}
}

func TestTasksAreOrderedForTheBoard(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	rows := []shared.Task{
		{ID: "done", Title: "done", Status: shared.StatusDone, CreatedAt: now, UpdatedAt: now},
		{ID: "open-late", Title: "open late", Status: shared.StatusOpen, DueAt: now.Add(48 * time.Hour), CreatedAt: now, UpdatedAt: now},
		{ID: "doing", Title: "doing", Status: shared.StatusDoing, CreatedAt: now, UpdatedAt: now},
		{ID: "open-soon", Title: "open soon", Status: shared.StatusOpen, DueAt: now.Add(time.Hour), CreatedAt: now, UpdatedAt: now},
	}
	for _, task := range rows {
		if err := db.PutTask(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.Tasks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"doing", "open-soon", "open-late", "done"}
	if len(got) != len(want) {
		t.Fatalf("got %d tasks", len(got))
	}
	for i, id := range want {
		if got[i].ID != id {
			t.Fatalf("order = %v, want %v", ids(got), want)
		}
	}
}

func ids(tasks []shared.Task) []string {
	out := make([]string, len(tasks))
	for i, t := range tasks {
		out[i] = t.ID
	}
	return out
}

func TestDeletedTasksAreHiddenButKept(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	if err := db.PutTask(ctx, shared.Task{ID: "a", Title: "a", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	tomb := shared.Task{ID: "a", Title: "a", CreatedAt: now, UpdatedAt: now.Add(time.Minute), DeletedAt: now.Add(time.Minute)}
	if err := db.PutTask(ctx, tomb); err != nil {
		t.Fatal(err)
	}
	tasks, err := db.Tasks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 0 {
		t.Fatalf("a tombstone should not show, got %d", len(tasks))
	}
	// But it is still there to push, so the deletion reaches other devices.
	dirty, err := db.DirtyTasks(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirty) != 1 || !dirty[0].Deleted() {
		t.Fatalf("dirty = %+v", dirty)
	}
}

func TestListsAndTags(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	rows := []shared.Task{
		{ID: "1", Title: "1", List: "工作", Tags: []string{"周报", "工作"}, CreatedAt: now, UpdatedAt: now},
		{ID: "2", Title: "2", List: "家里", Tags: []string{"购物"}, CreatedAt: now, UpdatedAt: now},
		{ID: "3", Title: "3", List: "工作", Tags: []string{"工作"}, CreatedAt: now, UpdatedAt: now},
	}
	for _, task := range rows {
		if err := db.PutTask(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	lists, err := db.Lists(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(lists) != 2 {
		t.Fatalf("lists = %v", lists)
	}
	tags, err := db.Tags(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(tags) != 3 {
		t.Fatalf("tags = %v", tags)
	}
}

func TestMeta(t *testing.T) {
	db := openDB(t)
	if v, err := db.Get("nope"); err != nil || v != "" {
		t.Fatalf("get = %q, %v", v, err)
	}
	if err := db.Set("k", "v"); err != nil {
		t.Fatal(err)
	}
	if v, _ := db.Get("k"); v != "v" {
		t.Fatalf("get = %q", v)
	}
	if err := db.Set("k", "v2"); err != nil {
		t.Fatal(err)
	}
	if v, _ := db.Get("k"); v != "v2" {
		t.Fatalf("get = %q", v)
	}
	if err := db.Delete("k"); err != nil {
		t.Fatal(err)
	}
	if v, _ := db.Get("k"); v != "" {
		t.Fatalf("get = %q", v)
	}
}
