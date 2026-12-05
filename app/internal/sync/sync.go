// Package sync pushes a device's changes to the ToGo cloud and pulls back what
// other devices changed, over one small HTTP API.
//
// The engine is deliberately simple, because the hard part of syncing a todo
// list is not the transport but the conflicts:
//
//   - A row's revision is assigned by the server and only increases. A push
//     names the revision it was based on. The server stores it when that is
//     still current, merges fields when it is not, and refuses a stale
//     whole-row replace. A client's clock is not a version.
//   - A deletion is a tombstone, kept in the log, so that it travels like any
//     other change. A stale push cannot clear one.
//   - The cursor is the highest server revision the device has stored. A
//     device whose clock runs fast cannot skip what the server wrote.
//
// Everything is best effort: a push that fails leaves the rows dirty and the
// next tick tries again, so a laptop that slept through a flight catches up
// when it lands.
package sync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	stdsync "sync"
	"time"

	"togo/app/internal/local"
	"togo/shared"
)

// Client talks to the cloud.
type Client struct {
	// mu guards BaseURL and Token so a request snapshots one pair. A server
	// change clears the token and publishes the new address under this lock,
	// which means a token is never sent to a cloud that did not mint it.
	mu stdsync.Mutex
	// BaseURL is the cloud's root, such as "https://togo.example.com".
	BaseURL string
	// Token authenticates the calls; empty means the device is signed out.
	Token string
	// HTTP is the transport; nil uses a client with sensible timeouts.
	HTTP *http.Client
	// UserAgent names the device in the server's logs.
	UserAgent string
	// TZ is the user's IANA time zone, sent so the server can step reminders.
	TZ string
}

// URL is the configured cloud, or "" when the app is local-only.
func (c *Client) URL() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.BaseURL
}

// HasToken reports whether a session token is loaded in memory.
func (c *Client) HasToken() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.TrimSpace(c.Token) != ""
}

func (c *Client) setToken(token string) {
	c.mu.Lock()
	c.Token = token
	c.mu.Unlock()
}

func (c *Client) setBaseURL(base string) {
	c.mu.Lock()
	c.BaseURL = base
	c.mu.Unlock()
}

// SetTZ records the user's IANA zone. Later requests send it as X-ToGo-TZ.
func (c *Client) SetTZ(tz string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.TZ = tz
	c.mu.Unlock()
}

// takeToken forgets the in-memory token and returns what it was.
func (c *Client) takeToken() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	token := c.Token
	c.Token = ""
	return token
}

// creds is one consistent view of the client for a single request.
type creds struct {
	baseURL   string
	token     string
	userAgent string
	tz        string
	http      *http.Client
}

func (c *Client) creds() creds {
	c.mu.Lock()
	defer c.mu.Unlock()
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	return creds{
		baseURL:   strings.TrimRight(c.BaseURL, "/"),
		token:     c.Token,
		userAgent: c.UserAgent,
		tz:        c.TZ,
		http:      hc,
	}
}

// Errors the engine reports.
var (
	// ErrSignedOut means there is no token: sync does nothing until sign-in.
	ErrSignedOut = errors.New("sync: not signed in")
	// ErrUnauthorized means the cloud refused the token, which signs the
	// device out.
	ErrUnauthorized = errors.New("sync: the token was refused")
)

// call sends a JSON request and decodes the answer.
func (c *Client) call(ctx context.Context, method, path string, body, out any) error {
	cred := c.creds()
	if strings.TrimSpace(cred.token) == "" {
		return ErrSignedOut
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, cred.baseURL+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cred.token)
	if cred.userAgent != "" {
		req.Header.Set("User-Agent", cred.userAgent)
	}
	if cred.tz != "" {
		req.Header.Set("X-ToGo-TZ", cred.tz)
	}
	res, err := cred.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return err
	}
	if res.StatusCode == http.StatusUnauthorized {
		return ErrUnauthorized
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		var problem shared.ErrorResponse
		if json.Unmarshal(payload, &problem) == nil && problem.Message != "" {
			return fmt.Errorf("%s", problem.Message)
		}
		return fmt.Errorf("sync: %s: %s", res.Status, truncate(string(payload), 200))
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(payload, out)
}

// Register creates an account and returns the session.
func (c *Client) Register(ctx context.Context, req shared.RegisterRequest) (shared.Session, error) {
	var session shared.Session
	err := c.callPublic(ctx, http.MethodPost, "/api/v1/auth/register", req, &session)
	return session, err
}

// Login signs in.
func (c *Client) Login(ctx context.Context, req shared.LoginRequest) (shared.Session, error) {
	var session shared.Session
	err := c.callPublic(ctx, http.MethodPost, "/api/v1/auth/login", req, &session)
	return session, err
}

// Me returns the account behind the token.
func (c *Client) Me(ctx context.Context) (shared.Account, error) {
	var account shared.Account
	err := c.call(ctx, http.MethodGet, "/api/v1/me", nil, &account)
	return account, err
}

// Logout forgets the token on the cloud.
func (c *Client) Logout(ctx context.Context) error {
	return c.call(ctx, http.MethodPost, "/api/v1/auth/logout", nil, nil)
}

// Health asks whether the cloud is up and what it can do.
func (c *Client) Health(ctx context.Context) (shared.Health, error) {
	var health shared.Health
	cred := c.creds()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cred.baseURL+"/healthz", nil)
	if err != nil {
		return health, err
	}
	res, err := cred.http.Do(req)
	if err != nil {
		return health, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return health, fmt.Errorf("sync: the service answered %s", res.Status)
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&health); err != nil {
		return health, err
	}
	return health, nil
}

// callPublic sends a request that needs no token.
func (c *Client) callPublic(ctx context.Context, method, path string, body, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	cred := c.creds()
	req, err := http.NewRequestWithContext(ctx, method, cred.baseURL+path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if cred.userAgent != "" {
		req.Header.Set("User-Agent", cred.userAgent)
	}
	res, err := cred.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return err
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		var problem shared.ErrorResponse
		if json.Unmarshal(payload, &problem) == nil && problem.Message != "" {
			return fmt.Errorf("%s", problem.Message)
		}
		return fmt.Errorf("sync: %s: %s", res.Status, truncate(string(payload), 200))
	}
	return json.Unmarshal(payload, out)
}

// TelegramConnect asks the cloud for a one-time link to the bot.
func (c *Client) TelegramConnect(ctx context.Context) (shared.TelegramStatus, error) {
	var status shared.TelegramStatus
	err := c.call(ctx, http.MethodPost, "/api/v1/telegram/link", map[string]any{}, &status)
	return status, err
}

// TelegramStatus reports whether this account's chat is linked.
func (c *Client) TelegramStatus(ctx context.Context) (shared.TelegramStatus, error) {
	var status shared.TelegramStatus
	err := c.call(ctx, http.MethodGet, "/api/v1/telegram/link", nil, &status)
	return status, err
}

// TelegramDisconnect forgets the linked chat.
func (c *Client) TelegramDisconnect(ctx context.Context) error {
	return c.call(ctx, http.MethodDelete, "/api/v1/telegram/link", nil, nil)
}

// Analyze asks the cloud's assistant to parse text into drafts.
func (c *Client) Analyze(ctx context.Context, req shared.AnalyzeRequest) (shared.AnalyzeResult, error) {
	var answer shared.AnalyzeResponse
	err := c.call(ctx, http.MethodPost, "/api/v1/ai/analyze", req, &answer)
	return answer.Result, err
}

// Transcribe uploads a WAV recording and returns what was said.
func (c *Client) Transcribe(ctx context.Context, wav []byte, language string) (shared.Transcript, error) {
	var out shared.Transcript
	cred := c.creds()
	if strings.TrimSpace(cred.token) == "" {
		return out, ErrSignedOut
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", "speech.wav")
	if err != nil {
		return out, err
	}
	if _, err := part.Write(wav); err != nil {
		return out, err
	}
	if language != "" {
		if err := mw.WriteField("language", language); err != nil {
			return out, err
		}
	}
	if err := mw.Close(); err != nil {
		return out, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cred.baseURL+"/api/v1/asr/transcribe", &body)
	if err != nil {
		return out, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+cred.token)
	if cred.userAgent != "" {
		req.Header.Set("User-Agent", cred.userAgent)
	}
	res, err := cred.http.Do(req)
	if err != nil {
		return out, err
	}
	defer res.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return out, err
	}
	if res.StatusCode == http.StatusUnauthorized {
		return out, ErrUnauthorized
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		var problem shared.ErrorResponse
		if json.Unmarshal(payload, &problem) == nil && problem.Message != "" {
			return out, fmt.Errorf("%s", problem.Message)
		}
		return out, fmt.Errorf("sync: %s: %s", res.Status, truncate(string(payload), 200))
	}
	if err := json.Unmarshal(payload, &out); err != nil {
		return out, err
	}
	return out, nil
}

// Push uploads the rows this device changed.
func (c *Client) Push(ctx context.Context, tasks []shared.Task, memories []shared.Memory) (shared.PushResult, error) {
	var result shared.PushResult
	body := shared.PushRequest{Tasks: tasks, Memories: memories}
	err := c.call(ctx, http.MethodPost, "/api/v1/sync/push", body, &result)
	return result, err
}

// Pull downloads rows whose server revision is greater than sinceRev.
func (c *Client) Pull(ctx context.Context, sinceRev int64, limit int) (shared.Snapshot, error) {
	var snap shared.Snapshot
	q := shared.PullQuery{SinceRev: sinceRev, Limit: limit}
	err := c.call(ctx, http.MethodPost, "/api/v1/sync/pull", q, &snap)
	return snap, err
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// ---- the engine ----

// CursorKey and TokenKey are the metadata keys the engine keeps.
const (
	CursorKey   = "sync.cursor"
	TokenKey    = "sync.token"
	EmailKey    = "sync.email"
	UserIDKey   = "sync.userID"
	ServerKey   = "sync.server"
	LastSyncKey = "sync.lastSync"
)

// SessionMetaKeys are the entries that belong to one cloud account. They are
// removed together when the device signs out or points at a different server.
func SessionMetaKeys() []string {
	return []string{TokenKey, CursorKey, EmailKey, UserIDKey, LastSyncKey}
}

// ErrServerChanged means the cloud address changed while a sign-in was in
// flight. The new session is not stored.
var ErrServerChanged = errors.New("服务器地址已经变了，请重新登录")

// errStaleSync means a sync started against a cloud the device has since left.
// Its rows and cursor must not be written.
var errStaleSync = errors.New("sync: the server changed")

// Engine runs sync for the app: it holds the client and the local database,
// and the two things the UI needs to know: whether syncing works, and when it
// last did.
type Engine struct {
	DB     *local.DB
	Client *Client
	// OnChange is called after a pull changed the local data, so that the UI
	// can refresh. It runs on the syncing goroutine.
	OnChange func()
	// OnState is called when the engine's state changes: "idle", "syncing",
	// "offline" or "error", with a message for the user.
	OnState func(state, message string)

	// mu guards generation and switching. Client.BaseURL and Client.Token have
	// their own lock; this one orders a server change against sync commits.
	mu         stdsync.Mutex
	generation uint64
	switching  bool
}

// State is what the UI shows about sync.
type State struct {
	// Server is the cloud's address, or "" when the app runs locally.
	Server string `json:"server,omitempty"`
	// SignedIn says the device holds a token.
	SignedIn bool `json:"signedIn"`
	// Email is the signed-in account, for the settings screen.
	Email string `json:"email,omitempty"`
	// LastSync is when a sync last succeeded, or the zero time.
	LastSync time.Time `json:"lastSync,omitzero"`
	// Status is "idle", "syncing", "offline" or "error".
	Status string `json:"status"`
	// Message explains the status when it is not idle.
	Message string `json:"message,omitempty"`
	// Pending counts the local changes not yet pushed.
	Pending int `json:"pending"`
}

// Generation is the count of session changes. Sign-in captures it and refuses
// to store a token when it has moved, which is how a login that raced a
// server change is dropped.
func (e *Engine) Generation() uint64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.generation
}

// LoadState reads the engine's state from the database.
func (e *Engine) LoadState(ctx context.Context) State {
	server := ""
	if e.Client != nil {
		server = e.Client.URL()
	}
	state := State{Status: "idle", Server: server}
	if token, _ := e.DB.Get(TokenKey); token != "" {
		state.SignedIn = true
	}
	state.Email, _ = e.DB.Get(EmailKey)
	if raw, _ := e.DB.Get(LastSyncKey); raw != "" {
		if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			state.LastSync = t
		}
	}
	dirty, _ := e.DB.DirtyTasks(ctx, 1000)
	memories, _ := e.DB.DirtyMemories(ctx, 1000)
	state.Pending = len(dirty) + len(memories)
	return state
}

// SwitchServer points the engine at baseURL.
//
// When the address is unchanged, apply(false) only needs to store whatever
// else the caller is saving. When it differs, the in-memory token is set
// aside first and apply(true) must persist the new address and delete
// SessionMetaKeys in one transaction. On failure the token is restored and
// the address stays. On success the new address is published with an empty
// token, so the old session cannot be presented to the new cloud.
//
// Local tasks and memories are left alone, dirty flags included. They are
// this device's copy. Rows still dirty upload after the next sign-in, the
// same path as connecting a server for the first time. Rows the previous
// cloud already accepted stay clean and are not pushed again unless the user
// edits them. Switching between two servers that both have history can
// therefore leave both sets in the local database; wiping it would delete
// work that exists only on this device.
func (e *Engine) SwitchServer(baseURL string, apply func(changed bool) error) error {
	if e == nil || e.Client == nil {
		if apply == nil {
			return nil
		}
		return apply(false)
	}
	e.mu.Lock()
	if e.Client.URL() == baseURL {
		e.mu.Unlock()
		if apply == nil {
			return nil
		}
		return apply(false)
	}
	token := e.Client.takeToken()
	e.switching = true
	e.generation++
	e.mu.Unlock()

	var err error
	if apply != nil {
		err = apply(true)
	}

	e.mu.Lock()
	e.switching = false
	if err != nil {
		e.Client.setToken(token)
		e.mu.Unlock()
		return err
	}
	e.Client.setBaseURL(baseURL)
	e.mu.Unlock()
	return nil
}

// Sync pushes the local changes and pulls the cloud's, in that order, so that
// the pull sees this device's own work already stored and the two do not
// fight. It returns the number of rows the cloud sent back.
func (e *Engine) Sync(ctx context.Context) (int, error) {
	if e.Client == nil || strings.TrimSpace(e.Client.URL()) == "" {
		return 0, nil
	}
	gen, ok := e.prepareToken()
	if !ok {
		return 0, ErrSignedOut
	}
	e.setState("syncing", "")

	if _, err := e.push(ctx, gen); err != nil {
		return e.failSync(err)
	}
	pulled, err := e.pull(ctx, gen)
	if err != nil {
		return e.failSync(err)
	}
	if err := e.finishSync(gen); err != nil {
		return e.failSync(err)
	}
	e.setState("idle", "")
	if pulled > 0 && e.OnChange != nil {
		e.OnChange()
	}
	return pulled, nil
}

// prepareToken loads the session token when the client has not got one yet.
// ok is false when there is no token, or a server switch is in progress and
// the token must not be reloaded from disk onto whatever address is current.
func (e *Engine) prepareToken() (gen uint64, ok bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.switching || e.Client == nil {
		return e.generation, false
	}
	if !e.Client.HasToken() {
		token, _ := e.DB.Get(TokenKey)
		e.Client.setToken(token)
	}
	if !e.Client.HasToken() {
		return e.generation, false
	}
	return e.generation, true
}

func (e *Engine) generationNow() uint64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.generation
}

func (e *Engine) failSync(err error) (int, error) {
	if errors.Is(err, errStaleSync) {
		e.setState("idle", "")
		return 0, nil
	}
	if errors.Is(err, ErrUnauthorized) {
		e.clearSession()
	}
	e.setState("error", err.Error())
	return 0, err
}

func (e *Engine) finishSync(gen uint64) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.generation != gen || e.switching {
		return errStaleSync
	}
	return e.DB.Set(LastSyncKey, time.Now().UTC().Format(time.RFC3339Nano))
}

// push sends every dirty row, in batches the cloud accepts.
func (e *Engine) push(ctx context.Context, gen uint64) (int, error) {
	total := 0
	for {
		if e.generationNow() != gen {
			return total, errStaleSync
		}
		tasks, err := e.DB.OutboxTasks(ctx, 200)
		if err != nil {
			return total, err
		}
		memories, err := e.DB.OutboxMemories(ctx, 200)
		if err != nil {
			return total, err
		}
		if len(tasks) == 0 && len(memories) == 0 {
			return total, nil
		}
		bodyTasks := make([]shared.Task, len(tasks))
		for i, row := range tasks {
			bodyTasks[i] = row.Task
		}
		bodyMemories := make([]shared.Memory, len(memories))
		for i, row := range memories {
			bodyMemories[i] = row.Memory
		}
		result, err := e.Client.Push(ctx, bodyTasks, bodyMemories)
		if err != nil {
			if e.generationNow() != gen {
				return total, errStaleSync
			}
			return total, err
		}
		if err := e.commitPush(ctx, gen, tasks, memories, result); err != nil {
			return total, err
		}
		total += result.TasksApplied + result.MemoriesApplied
		appliedTasks := 0
		for _, row := range result.TaskResults {
			if row.Applied {
				appliedTasks++
			}
		}
		appliedMemories := 0
		for _, row := range result.MemoryResults {
			if row.Applied {
				appliedMemories++
			}
		}
		if appliedTasks == 0 && appliedMemories == 0 {
			return total, nil
		}
	}
}

// commitPush records each row's result only while this sync is still current.
func (e *Engine) commitPush(ctx context.Context, gen uint64, tasks []local.OutboxTask, memories []local.OutboxMemory, result shared.PushResult) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.generation != gen || e.switching {
		return errStaleSync
	}
	byTask := map[string]shared.RowResult{}
	for _, row := range result.TaskResults {
		byTask[row.ID] = row
	}
	for _, sent := range tasks {
		row, ok := byTask[sent.Task.ID]
		if !ok {
			row = shared.RowResult{ID: sent.Task.ID}
		}
		if err := e.DB.AckTask(ctx, local.TaskAck{
			ID: sent.Task.ID, Rev: row.Rev, EditSeq: sent.EditSeq, Applied: row.Applied, Merged: row.Merged, Task: row.Task,
		}); err != nil {
			return err
		}
	}
	byMemory := map[string]shared.RowResult{}
	for _, row := range result.MemoryResults {
		byMemory[row.ID] = row
	}
	for _, sent := range memories {
		row, ok := byMemory[sent.Memory.ID]
		if !ok {
			row = shared.RowResult{ID: sent.Memory.ID}
		}
		if err := e.DB.AckMemory(ctx, local.MemoryAck{
			ID: sent.Memory.ID, Rev: row.Rev, EditSeq: sent.EditSeq, Applied: row.Applied, Merged: row.Merged, Memory: row.Memory,
		}); err != nil {
			return err
		}
	}
	return nil
}

// pull downloads the cloud's changes page by page.
func (e *Engine) pull(ctx context.Context, gen uint64) (int, error) {
	since := cursorRev(e.DB)
	total := 0
	for pages := 0; pages < 50; pages++ {
		if e.generationNow() != gen {
			return total, errStaleSync
		}
		snap, err := e.Client.Pull(ctx, since, 500)
		if err != nil {
			if e.generationNow() != gen {
				return total, errStaleSync
			}
			return total, err
		}
		n, err := e.commitPull(ctx, gen, snap)
		if err != nil {
			return total, err
		}
		total += n
		if snap.Cursor > since {
			since = snap.Cursor
		}
		if !snap.MoreTasks && !snap.MoreMemories {
			break
		}
	}
	return total, nil
}

// cursorRev reads the stored revision cursor. A cursor left by an older
// build is a timestamp; that device pulls from the beginning once, which
// cannot skip a row.
func cursorRev(db *local.DB) int64 {
	raw, _ := db.Get(CursorKey)
	if raw == "" {
		return 0
	}
	var n int64
	for _, c := range raw {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int64(c-'0')
	}
	return n
}

// commitPull writes one page only when this sync is still the current one.
func (e *Engine) commitPull(ctx context.Context, gen uint64, snap shared.Snapshot) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.generation != gen || e.switching {
		return 0, errStaleSync
	}
	n := 0
	for _, task := range snap.Tasks {
		if err := e.DB.PutCleanTask(ctx, task); err != nil {
			return n, err
		}
		n++
	}
	for _, memory := range snap.Memories {
		if err := e.DB.PutCleanMemory(ctx, memory); err != nil {
			return n, err
		}
		n++
	}
	if err := e.DB.Set(CursorKey, strconv.FormatInt(snap.Cursor, 10)); err != nil {
		return n, err
	}
	return n, nil
}

// SignIn stores a session the UI obtained from the cloud.
func (e *Engine) SignIn(session shared.Session) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.switching {
		return ErrServerChanged
	}
	return e.storeSessionLocked(session)
}

// SignInOn stores a session only when the cloud address is still the one the
// sign-in started against. A server change in between returns ErrServerChanged
// and keeps the token out of the database.
func (e *Engine) SignInOn(session shared.Session, gen uint64, baseURL string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.Client == nil || e.switching || e.generation != gen || e.Client.URL() != baseURL {
		return ErrServerChanged
	}
	return e.storeSessionLocked(session)
}

func (e *Engine) storeSessionLocked(session shared.Session) error {
	if err := e.DB.Set(TokenKey, session.Token); err != nil {
		return err
	}
	if err := e.DB.Set(EmailKey, session.User.Email); err != nil {
		return err
	}
	if err := e.DB.Set(UserIDKey, session.User.ID); err != nil {
		return err
	}
	// A different account starts from the beginning: the previous cursor
	// belongs to someone else's data.
	_ = e.DB.Delete(CursorKey)
	if e.Client != nil {
		e.Client.setToken(session.Token)
	}
	e.generation++
	return nil
}

// SignOut forgets the session on this device.
func (e *Engine) SignOut(ctx context.Context) error {
	if e.Client != nil && e.Client.HasToken() {
		_ = e.Client.Logout(ctx)
	}
	e.clearSession()
	if e.OnChange != nil {
		e.OnChange()
	}
	return nil
}

// clearSession forgets the token, cursor and account of a device the cloud no
// longer trusts.
func (e *Engine) clearSession() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.dropSession()
	e.generation++
}

func (e *Engine) dropSession() {
	for _, key := range SessionMetaKeys() {
		_ = e.DB.Delete(key)
	}
	if e.Client != nil {
		e.Client.setToken("")
	}
}

func (e *Engine) setState(state, message string) {
	if e.OnState != nil {
		e.OnState(state, message)
	}
}
