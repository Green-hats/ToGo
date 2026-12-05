package sync

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"togo/app/internal/local"
	"togo/shared"
)

// fakeCloud is a minimal stand-in for the ToGo server, enough to exercise the
// engine's push/pull protocol.
type fakeCloud struct {
	t       *testing.T
	now     time.Time
	tasks   map[string]shared.Task
	order   []string
	nextRev int64
	pushLog []shared.PushRequest
	// reject makes every push report the row as rejected, as the real server
	// does when it holds a newer version.
	reject bool
	// unauthorized makes every call fail with 401.
	unauthorized bool
}

func newFakeCloud(t *testing.T) *fakeCloud {
	return &fakeCloud{t: t, now: time.Date(2026, 3, 4, 9, 0, 0, 0, time.UTC), tasks: map[string]shared.Task{}}
}

func (f *fakeCloud) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/sync/push", func(w http.ResponseWriter, r *http.Request) {
		if f.unauthorized {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var req shared.PushRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			f.t.Fatal(err)
		}
		f.pushLog = append(f.pushLog, req)
		result := shared.PushResult{ServerTime: f.now}
		for _, task := range req.Tasks {
			if f.reject {
				result.TasksRejected = append(result.TasksRejected, task.ID)
				result.TaskResults = append(result.TaskResults, shared.RowResult{ID: task.ID, Task: &task})
				continue
			}
			if f.nextRev == 0 {
				f.nextRev = 1
			}
			rev := f.nextRev
			f.nextRev++
			stored := task
			stored.Rev = rev
			stored.BaseRev = 0
			stored.Fields = nil
			f.tasks[task.ID] = stored
			if !containsID(f.order, task.ID) {
				f.order = append(f.order, task.ID)
			}
			result.TasksApplied++
			copy := stored
			result.TaskResults = append(result.TaskResults, shared.RowResult{ID: task.ID, Rev: rev, Applied: true, Task: &copy})
		}
		writeJSON(w, result)
	})
	mux.HandleFunc("POST /api/v1/sync/pull", func(w http.ResponseWriter, r *http.Request) {
		if f.unauthorized {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var q shared.PullQuery
		_ = json.NewDecoder(r.Body).Decode(&q)
		snap := shared.Snapshot{ServerTime: f.now, Cursor: q.SinceRev, Tasks: []shared.Task{}, Memories: []shared.Memory{}}
		for _, id := range f.order {
			task := f.tasks[id]
			if task.Rev == 0 {
				task.Rev = 1
			}
			if task.Rev <= q.SinceRev {
				continue
			}
			snap.Tasks = append(snap.Tasks, task)
			if task.Rev > snap.Cursor {
				snap.Cursor = task.Rev
			}
		}
		writeJSON(w, snap)
	})
	return mux
}

func containsID(ids []string, id string) bool {
	for _, existing := range ids {
		if existing == id {
			return true
		}
	}
	return false
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func newEngine(t *testing.T, cloud *fakeCloud) *Engine {
	t.Helper()
	db, err := local.Open(filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	api := httptest.NewServer(cloud.handler())
	t.Cleanup(api.Close)
	return &Engine{DB: db, Client: &Client{BaseURL: api.URL, Token: "token"}}
}

func TestSyncPushesLocalChanges(t *testing.T) {
	cloud := newFakeCloud(t)
	engine := newEngine(t, cloud)
	ctx := context.Background()

	task := shared.Task{
		ID: "t1", Title: "交周报", Status: shared.StatusOpen, Priority: shared.PriorityHigh,
		CreatedAt: cloud.now, UpdatedAt: cloud.now,
	}
	if err := engine.DB.PutTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	dirty, err := engine.DB.DirtyTasks(ctx, 10)
	if err != nil || len(dirty) != 1 {
		t.Fatalf("dirty = %d, %v", len(dirty), err)
	}

	if _, err := engine.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if len(cloud.pushLog) != 1 || len(cloud.pushLog[0].Tasks) != 1 {
		t.Fatalf("push log = %+v", cloud.pushLog)
	}
	if cloud.pushLog[0].Tasks[0].Title != "交周报" {
		t.Fatalf("pushed = %+v", cloud.pushLog[0].Tasks[0])
	}
	dirty, err = engine.DB.DirtyTasks(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirty) != 0 {
		t.Fatalf("the pushed row should be clean, got %d dirty", len(dirty))
	}
}

func TestSyncPullsRemoteChanges(t *testing.T) {
	cloud := newFakeCloud(t)
	engine := newEngine(t, cloud)
	ctx := context.Background()

	remote := shared.Task{
		ID: "t2", Title: "买牛奶", Status: shared.StatusOpen,
		CreatedAt: cloud.now, UpdatedAt: cloud.now, Rev: 1,
	}
	cloud.tasks["t2"] = remote
	cloud.order = append(cloud.order, "t2")

	pulled, err := engine.Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if pulled != 1 {
		t.Fatalf("pulled = %d", pulled)
	}
	got, err := engine.DB.Task(ctx, "t2")
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "买牛奶" {
		t.Fatalf("task = %+v", got)
	}
	// A pulled row is the cloud's: it must not come back as a local change.
	dirty, err := engine.DB.DirtyTasks(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirty) != 0 {
		t.Fatalf("pulled rows should be clean, got %d", len(dirty))
	}
}

func TestSyncCursorSkipsOldRows(t *testing.T) {
	cloud := newFakeCloud(t)
	engine := newEngine(t, cloud)
	ctx := context.Background()

	old := shared.Task{ID: "old", Title: "旧的", Status: shared.StatusOpen,
		CreatedAt: cloud.now.Add(-time.Hour), UpdatedAt: cloud.now.Add(-time.Hour), Rev: 1}
	cloud.tasks["old"] = old
	cloud.order = append(cloud.order, "old")

	if _, err := engine.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	// The next sync starts after the cursor, so nothing comes again.
	pulled, err := engine.Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if pulled != 0 {
		t.Fatalf("a second sync pulled %d rows it already had", pulled)
	}
}

func TestSyncClearsItselfOnUnauthorized(t *testing.T) {
	cloud := newFakeCloud(t)
	engine := newEngine(t, cloud)
	ctx := context.Background()
	if err := engine.SignIn(shared.Session{Token: "bad", User: shared.Account{ID: "u", Email: "a@b.com"}}); err != nil {
		t.Fatal(err)
	}
	cloud.unauthorized = true

	if _, err := engine.Sync(ctx); err == nil {
		t.Fatal("expected an error")
	} else if err != ErrUnauthorized {
		t.Fatalf("err = %v", err)
	}
	if token, _ := engine.DB.Get(TokenKey); token != "" {
		t.Fatalf("the token should be gone, got %q", token)
	}
	if engine.Client.Token != "" {
		t.Fatal("the client should forget its token too")
	}
}

func TestSignInResetsTheCursor(t *testing.T) {
	cloud := newFakeCloud(t)
	engine := newEngine(t, cloud)
	if err := engine.DB.Set(CursorKey, "2026-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if err := engine.SignIn(shared.Session{Token: "t", User: shared.Account{ID: "u", Email: "a@b.com"}}); err != nil {
		t.Fatal(err)
	}
	if cursor, _ := engine.DB.Get(CursorKey); cursor != "" {
		t.Fatalf("cursor = %q, a new account starts over", cursor)
	}
	state := engine.LoadState(context.Background())
	if !state.SignedIn || state.Email != "a@b.com" {
		t.Fatalf("state = %+v", state)
	}
}

func TestPullPagesThroughMore(t *testing.T) {
	// The fake answers one page; the engine must stop when the cloud says no
	// more wait, rather than spin forever.
	cloud := newFakeCloud(t)
	engine := newEngine(t, cloud)
	ctx := context.Background()
	cloud.tasks["a"] = shared.Task{ID: "a", Title: "a", UpdatedAt: cloud.now, CreatedAt: cloud.now, Rev: 1}
	cloud.tasks["b"] = shared.Task{ID: "b", Title: "b", UpdatedAt: cloud.now, CreatedAt: cloud.now, Rev: 2}
	cloud.order = []string{"a", "b"}
	pulled, err := engine.Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if pulled != 2 {
		t.Fatalf("pulled = %d", pulled)
	}
}

func TestSignOutClearsSession(t *testing.T) {
	cloud := newFakeCloud(t)
	engine := newEngine(t, cloud)
	ctx := context.Background()
	if err := engine.SignIn(shared.Session{Token: "t", User: shared.Account{ID: "u", Email: "a@b.com"}}); err != nil {
		t.Fatal(err)
	}
	changes := 0
	engine.OnChange = func() { changes++ }
	if err := engine.SignOut(ctx); err != nil {
		t.Fatal(err)
	}
	if state := engine.LoadState(ctx); state.SignedIn {
		t.Fatalf("state = %+v", state)
	}
	if changes != 1 {
		t.Fatalf("OnChange ran %d times", changes)
	}
}

func TestSyncDropsResultsAfterServerSwitch(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/sync/pull", func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		writeJSON(w, shared.Snapshot{
			ServerTime: time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC),
			Tasks: []shared.Task{{
				ID: "from-a", Title: "来自旧服务器", Status: shared.StatusOpen,
				CreatedAt: time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC),
				UpdatedAt: time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC),
			}},
		})
	})
	api := httptest.NewServer(mux)
	defer api.Close()

	db, err := local.Open(filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	engine := &Engine{DB: db, Client: &Client{BaseURL: api.URL, Token: "token"}}
	if err := db.Set(TokenKey, "token"); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		_, syncErr := engine.Sync(ctx)
		errCh <- syncErr
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("sync never reached pull")
	}
	if err := engine.SwitchServer("https://b.example", func(changed bool) error {
		if !changed {
			t.Fatal("expected the address to change")
		}
		for _, key := range SessionMetaKeys() {
			if err := db.Delete(key); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	close(release)

	if err := <-errCh; err != nil {
		t.Fatal(err)
	}
	if _, err := db.Task(context.Background(), "from-a"); err == nil {
		t.Fatal("a row from the old server was applied after the switch")
	}
	if cursor, _ := db.Get(CursorKey); cursor != "" {
		t.Fatalf("cursor = %q", cursor)
	}
	if engine.Client.URL() != "https://b.example" {
		t.Fatalf("url = %q", engine.Client.URL())
	}
	if engine.Client.HasToken() {
		t.Fatal("token survived the switch")
	}
}
