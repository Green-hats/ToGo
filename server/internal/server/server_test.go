package server

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"togo/parser"
	"togo/server/internal/telegram"
	"togo/server/store"
	"togo/shared"
)

// fixture is a running server with a fresh database.
type fixture struct {
	t   *testing.T
	api *httptest.Server
	db  *store.Store
	srv *Server
	now time.Time
}

func newFixture(t *testing.T, tune ...func(*Config)) *fixture {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	f := &fixture{t: t, db: db, now: time.Date(2026, 3, 4, 9, 0, 0, 0, time.UTC)}
	cfg := Config{
		Store:       db,
		Secret:      "test-secret",
		AllowSignup: true,
		AI:          parser.NewFallback(time.UTC),
		Logger:      slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})),
		Now:         func() time.Time { return f.now },
	}
	for _, fn := range tune {
		fn(&cfg)
	}
	f.srv = New(cfg)
	f.api = httptest.NewServer(f.srv)
	t.Cleanup(f.api.Close)
	return f
}

// do sends a request with the body as JSON and returns the status and the
// decoded answer.
func (f *fixture) do(method, path, token string, body any, header map[string]string, out any) int {
	f.t.Helper()
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else {
		raw, err := json.Marshal(body)
		if err != nil {
			f.t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, f.api.URL+path, reader)
	if err != nil {
		f.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	res, err := f.api.Client().Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer res.Body.Close()
	if out != nil {
		if err := json.NewDecoder(res.Body).Decode(out); err != nil && res.StatusCode != http.StatusNoContent {
			f.t.Fatalf("%s %s: decode: %v", method, path, err)
		}
	}
	return res.StatusCode
}

// register creates an account and returns its token.
func (f *fixture) register(email string) shared.Session {
	f.t.Helper()
	var session shared.Session
	if code := f.do(http.MethodPost, "/api/v1/auth/register", "", shared.RegisterRequest{
		Email: email, Password: "correct horse", Name: "测试",
	}, nil, &session); code != http.StatusOK {
		f.t.Fatalf("register: status %d", code)
	}
	return session
}

func TestHealth(t *testing.T) {
	f := newFixture(t)
	var health shared.Health
	if code := f.do(http.MethodGet, "/healthz", "", nil, nil, &health); code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	if !health.OK || health.AI != true || health.ASR != false {
		t.Fatalf("health = %+v", health)
	}
	if !health.Time.Equal(f.now) {
		t.Fatalf("health time = %v", health.Time)
	}
}

func TestRegisterLoginAndMe(t *testing.T) {
	f := newFixture(t)
	session := f.register("ada@example.com")
	if session.Token == "" || session.User.Email != "ada@example.com" {
		t.Fatalf("session = %+v", session)
	}

	// A second registration with the same email conflicts.
	if code := f.do(http.MethodPost, "/api/v1/auth/register", "", shared.RegisterRequest{
		Email: "ADA@example.com", Password: "correct horse",
	}, nil, nil); code != http.StatusConflict {
		t.Fatalf("duplicate status = %d", code)
	}

	// A short password is refused.
	if code := f.do(http.MethodPost, "/api/v1/auth/register", "", shared.RegisterRequest{
		Email: "bob@example.com", Password: "short",
	}, nil, nil); code != http.StatusBadRequest {
		t.Fatalf("short password status = %d", code)
	}

	var me shared.Account
	if code := f.do(http.MethodGet, "/api/v1/me", session.Token, nil, nil, &me); code != http.StatusOK {
		t.Fatalf("me status = %d", code)
	}
	if me.ID != session.User.ID {
		t.Fatalf("me = %+v", me)
	}

	// Logging in with the same account yields a working token.
	var login shared.Session
	if code := f.do(http.MethodPost, "/api/v1/auth/login", "", shared.LoginRequest{
		Email: "ada@example.com", Password: "correct horse", Device: "mac",
	}, nil, &login); code != http.StatusOK {
		t.Fatalf("login status = %d", code)
	}
	if login.Token == session.Token {
		t.Fatal("a new login should get a new token")
	}

	// A wrong password is refused, and the message does not say why.
	var problem shared.ErrorResponse
	if code := f.do(http.MethodPost, "/api/v1/auth/login", "", shared.LoginRequest{
		Email: "ada@example.com", Password: "wrong horse",
	}, nil, &problem); code != http.StatusUnauthorized {
		t.Fatalf("bad login status = %d", code)
	}

	// Logging out kills the token it used.
	if code := f.do(http.MethodPost, "/api/v1/auth/logout", login.Token, nil, nil, nil); code != http.StatusNoContent {
		t.Fatalf("logout status = %d", code)
	}
	if code := f.do(http.MethodGet, "/api/v1/me", login.Token, nil, nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("token after logout = %d", code)
	}
	if code := f.do(http.MethodGet, "/api/v1/me", session.Token, nil, nil, nil); code != http.StatusOK {
		t.Fatalf("another token should keep working, got %d", code)
	}
}

func TestClosedSignup(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.AllowSignup = false; c.SignupToken = "let-me-in" })

	// The first account is always allowed, so a deployment can be set up.
	f.register("first@example.com")

	if code := f.do(http.MethodPost, "/api/v1/auth/register", "", shared.RegisterRequest{
		Email: "second@example.com", Password: "correct horse",
	}, nil, nil); code != http.StatusForbidden {
		t.Fatalf("closed signup status = %d", code)
	}
	if code := f.do(http.MethodPost, "/api/v1/auth/register", "", shared.RegisterRequest{
		Email: "second@example.com", Password: "correct horse",
	}, map[string]string{"X-Signup-Token": "wrong"}, nil); code != http.StatusForbidden {
		t.Fatalf("wrong token status = %d", code)
	}
	if code := f.do(http.MethodPost, "/api/v1/auth/register", "", shared.RegisterRequest{
		Email: "second@example.com", Password: "correct horse",
	}, map[string]string{"X-Signup-Token": "let-me-in"}, nil); code != http.StatusOK {
		t.Fatalf("right token status = %d", code)
	}
}

func TestAuthRequired(t *testing.T) {
	f := newFixture(t)
	for _, path := range []string{"/api/v1/me", "/api/v1/sync/push", "/api/v1/sync/pull", "/api/v1/ai/analyze"} {
		method := http.MethodPost
		if path == "/api/v1/me" {
			method = http.MethodGet
		}
		if code := f.do(method, path, "", map[string]any{}, nil, nil); code != http.StatusUnauthorized {
			t.Fatalf("%s without a token: %d", path, code)
		}
		if code := f.do(method, path, "not-a-real-token", map[string]any{}, nil, nil); code != http.StatusUnauthorized {
			t.Fatalf("%s with a bad token: %d", path, code)
		}
	}
}

func TestPushAndPull(t *testing.T) {
	f := newFixture(t)
	session := f.register("ada@example.com")

	created := f.now
	task := shared.Task{
		ID: "t-1", Title: "交周报", Status: shared.StatusOpen, Priority: shared.PriorityHigh,
		CreatedAt: created, UpdatedAt: created,
	}
	var pushed shared.PushResult
	if code := f.do(http.MethodPost, "/api/v1/sync/push", session.Token, shared.PushRequest{
		Tasks: []shared.Task{task},
		Memories: []shared.Memory{{
			ID: "m-1", Kind: shared.MemoryPreference, Text: "上午十点提醒", Pinned: true,
			CreatedAt: created, UpdatedAt: created,
		}},
	}, nil, &pushed); code != http.StatusOK {
		t.Fatalf("push status = %d", code)
	}
	if pushed.TasksApplied != 1 || pushed.MemoriesApplied != 1 || len(pushed.TasksRejected) != 0 {
		t.Fatalf("push = %+v", pushed)
	}
	if len(pushed.TaskResults) != 1 || pushed.TaskResults[0].Rev == 0 {
		t.Fatalf("push results = %+v", pushed.TaskResults)
	}

	var snap shared.Snapshot
	if code := f.do(http.MethodPost, "/api/v1/sync/pull", session.Token, shared.PullQuery{}, nil, &snap); code != http.StatusOK {
		t.Fatalf("pull status = %d", code)
	}
	if len(snap.Tasks) != 1 || snap.Tasks[0].Title != "交周报" || snap.Tasks[0].Priority != shared.PriorityHigh {
		t.Fatalf("tasks = %+v", snap.Tasks)
	}
	if len(snap.Memories) != 1 || !snap.Memories[0].Pinned {
		t.Fatalf("memories = %+v", snap.Memories)
	}

	// A whole-row push based on nothing, with a clock in the past, does not
	// replace the stored row.
	stale := task
	stale.Title = "旧的标题"
	stale.UpdatedAt = created.Add(-time.Hour)
	var again shared.PushResult
	if code := f.do(http.MethodPost, "/api/v1/sync/push", session.Token, shared.PushRequest{Tasks: []shared.Task{stale}}, nil, &again); code != http.StatusOK {
		t.Fatalf("stale push status = %d", code)
	}
	if again.TasksApplied != 0 || len(again.TasksRejected) != 1 {
		t.Fatalf("stale push = %+v", again)
	}

	// A pull from the revision cursor does not return the same rows again.
	if code := f.do(http.MethodPost, "/api/v1/sync/pull", session.Token, shared.PullQuery{SinceRev: snap.Cursor}, nil, &snap); code != http.StatusOK {
		t.Fatalf("incremental pull status = %d", code)
	}
	if len(snap.Tasks) != 0 {
		t.Fatalf("a pull from the cursor should be empty, got %+v", snap.Tasks)
	}

	// A later edit, based on the stored revision, appears after that cursor.
	cursor := snap.Cursor
	f.now = f.now.Add(time.Minute)
	updated := task
	updated.Title = "交周报（新版）"
	updated.Status = shared.StatusDone
	updated.DoneAt = f.now
	updated.UpdatedAt = time.Date(1999, 1, 1, 0, 0, 0, 0, time.UTC)
	updated.BaseRev = pushed.TaskResults[0].Rev
	if code := f.do(http.MethodPost, "/api/v1/sync/push", session.Token, shared.PushRequest{Tasks: []shared.Task{updated}}, nil, nil); code != http.StatusOK {
		t.Fatalf("update status = %d", code)
	}
	if code := f.do(http.MethodPost, "/api/v1/sync/pull", session.Token, shared.PullQuery{SinceRev: cursor}, nil, &snap); code != http.StatusOK {
		t.Fatalf("pull status = %d", code)
	}
	found := false
	for _, got := range snap.Tasks {
		if got.ID == "t-1" && got.Status == shared.StatusDone && got.Title == "交周报（新版）" {
			found = true
		}
	}
	if !found {
		t.Fatalf("the update should be in the snapshot: %+v", snap.Tasks)
	}
}

func TestSyncIsolation(t *testing.T) {
	f := newFixture(t)
	ada := f.register("ada@example.com")
	bob := f.register("bob@example.com")

	task := shared.Task{ID: "shared-id", Title: "ada 的任务", Status: shared.StatusOpen, CreatedAt: f.now, UpdatedAt: f.now}
	if code := f.do(http.MethodPost, "/api/v1/sync/push", ada.Token, shared.PushRequest{Tasks: []shared.Task{task}}, nil, nil); code != http.StatusOK {
		t.Fatalf("push status = %d", code)
	}

	var snap shared.Snapshot
	if code := f.do(http.MethodPost, "/api/v1/sync/pull", bob.Token, shared.PullQuery{}, nil, &snap); code != http.StatusOK {
		t.Fatalf("pull status = %d", code)
	}
	if len(snap.Tasks) != 0 {
		t.Fatalf("bob sees %d of ada's tasks", len(snap.Tasks))
	}
}

func TestPushValidation(t *testing.T) {
	f := newFixture(t)
	session := f.register("ada@example.com")
	if code := f.do(http.MethodPost, "/api/v1/sync/push", session.Token, shared.PushRequest{
		Tasks: []shared.Task{{Title: "no id"}},
	}, nil, nil); code != http.StatusBadRequest {
		t.Fatalf("missing id status = %d", code)
	}
}

func TestAnalyze(t *testing.T) {
	f := newFixture(t)
	session := f.register("ada@example.com")

	var answer shared.AnalyzeResponse
	if code := f.do(http.MethodPost, "/api/v1/ai/analyze", session.Token, shared.AnalyzeRequest{
		Text: "明天下午三点交周报 #工作",
		Now:  f.now,
		TZ:   "Asia/Shanghai",
	}, nil, &answer); code != http.StatusOK {
		t.Fatalf("analyze status = %d", code)
	}
	if len(answer.Result.Drafts) != 1 {
		t.Fatalf("drafts = %+v", answer.Result.Drafts)
	}
	draft := answer.Result.Drafts[0]
	if draft.Title != "交周报" || draft.DueAt.IsZero() {
		t.Fatalf("draft = %+v", draft)
	}

	// Empty text is refused.
	if code := f.do(http.MethodPost, "/api/v1/ai/analyze", session.Token, shared.AnalyzeRequest{Text: "  "}, nil, nil); code != http.StatusBadRequest {
		t.Fatalf("empty text status = %d", code)
	}
}

func TestAnalyzeDailyLimit(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.MaxAnalyzePerDay = 2 })
	session := f.register("ada@example.com")
	for i := range 2 {
		if code := f.do(http.MethodPost, "/api/v1/ai/analyze", session.Token, shared.AnalyzeRequest{Text: "买牛奶"}, nil, nil); code != http.StatusOK {
			t.Fatalf("call %d status = %d", i+1, code)
		}
	}
	var problem shared.ErrorResponse
	if code := f.do(http.MethodPost, "/api/v1/ai/analyze", session.Token, shared.AnalyzeRequest{Text: "买牛奶"}, nil, &problem); code != http.StatusTooManyRequests {
		t.Fatalf("over the limit status = %d", code)
	}
	if problem.Code != shared.ErrCodeRateLimited {
		t.Fatalf("code = %q", problem.Code)
	}
	// The next day starts over.
	f.now = f.now.Add(24 * time.Hour)
	if code := f.do(http.MethodPost, "/api/v1/ai/analyze", session.Token, shared.AnalyzeRequest{Text: "买牛奶"}, nil, nil); code != http.StatusOK {
		t.Fatalf("next day status = %d", code)
	}
}

func TestTranscribeNotConfigured(t *testing.T) {
	f := newFixture(t)
	session := f.register("ada@example.com")
	if code := f.do(http.MethodPost, "/api/v1/asr/transcribe", session.Token, map[string]string{}, nil, nil); code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d", code)
	}
}

func TestUnknownFieldsAreRefused(t *testing.T) {
	f := newFixture(t)
	req, err := http.NewRequest(http.MethodPost, f.api.URL+"/api/v1/auth/register",
		bytes.NewReader([]byte(`{"email":"a@b.com","password":"correct horse","admin":true}`)))
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.api.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, an unknown field should be refused", res.StatusCode)
	}
}

func TestServerRecoversFromPanic(t *testing.T) {
	// A nil store would panic in a handler; the outer recovery must answer 500
	// rather than take the process down.
	s := New(Config{Store: nil, Now: time.Now, Logger: slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError + 1}))})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/register", bytes.NewReader([]byte(`{"email":"a@b.com","password":"correct horse"}`)))
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestTelegramLinkEndpoint(t *testing.T) {
	f := newFixture(t, func(cfg *Config) {
		cfg.TelegramToken = "test-token"
		cfg.BotUsername = func(context.Context) (string, error) { return "togo_bot", nil }
	})
	session := f.register("ada@example.com")
	var status shared.TelegramStatus
	if code := f.do(http.MethodPost, "/api/v1/telegram/link", session.Token, map[string]any{}, nil, &status); code != http.StatusOK {
		t.Fatalf("connect: status %d", code)
	}
	if status.URL != telegram.StartURL("togo_bot", status.Code) || status.Code == "" {
		t.Fatalf("link = %+v", status)
	}
	if _, err := f.db.RedeemTelegramCode(context.Background(), status.Code, 42, "ada", f.now); err != nil {
		t.Fatal(err)
	}
	var got shared.TelegramStatus
	if code := f.do(http.MethodGet, "/api/v1/telegram/link", session.Token, nil, nil, &got); code != http.StatusOK || !got.Linked || got.Chat != "ada" {
		t.Fatalf("status %d %+v", code, got)
	}
	if _, err := f.db.RedeemTelegramCode(context.Background(), status.Code, 7, "other", f.now.Add(time.Minute)); err == nil {
		t.Fatal("a spent code should not link another chat")
	}
	if code := f.do(http.MethodDelete, "/api/v1/telegram/link", session.Token, nil, nil, nil); code != http.StatusNoContent {
		t.Fatalf("disconnect: status %d", code)
	}
	if code := f.do(http.MethodGet, "/api/v1/telegram/link", session.Token, nil, nil, &got); code != http.StatusOK || got.Linked {
		t.Fatalf("after disconnect: %d %+v", code, got)
	}

	plain := newFixture(t)
	session = plain.register("bea@example.com")
	if code := plain.do(http.MethodPost, "/api/v1/telegram/link", session.Token, map[string]any{}, nil, nil); code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured connect: status %d", code)
	}
}

func TestStoreClockIsUTC(t *testing.T) {
	// The database stores milliseconds since the epoch, which must not depend
	// on the process's local time zone.
	ctx := context.Background()
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.CreateUser(ctx, store.User{ID: "u", Email: "a@b.com", PasswordHash: "h", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	user, err := db.UserByEmail(ctx, "a@b.com")
	if err != nil {
		t.Fatal(err)
	}
	if user.CreatedAt.Location() != time.UTC {
		t.Fatalf("location = %v", user.CreatedAt.Location())
	}
}
