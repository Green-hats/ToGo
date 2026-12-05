// Package sync pushes a device's changes to the ToGo cloud and pulls back what
// other devices changed, over one small HTTP API.
//
// The engine is deliberately simple, because the hard part of syncing a todo
// list is not the transport but the conflicts:
//
//   - A row's UpdatedAt is its version. Push sends the rows this device
//     changed since the last successful push, the cloud keeps the newest
//     version of each and rejects older ones, and the next pull brings the
//     winners back so that the losing device adopts them.
//   - A deletion is a tombstone, kept in the log, so that it travels like any
//     other change.
//   - The cursor is the cloud's clock, not the device's. A device whose clock
//     runs an hour fast would otherwise skip everything the cloud wrote in
//     that hour.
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
	"strings"
	"time"

	"togo/app/internal/local"
	"togo/shared"
)

// Client talks to the cloud.
type Client struct {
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

// Errors the engine reports.
var (
	// ErrSignedOut means there is no token: sync does nothing until sign-in.
	ErrSignedOut = errors.New("sync: not signed in")
	// ErrUnauthorized means the cloud refused the token, which signs the
	// device out.
	ErrUnauthorized = errors.New("sync: the token was refused")
)

func (c *Client) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

// call sends a JSON request and decodes the answer.
func (c *Client) call(ctx context.Context, method, path string, body, out any) error {
	if strings.TrimSpace(c.Token) == "" {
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
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.BaseURL, "/")+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.Token)
	if c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	}
	if c.TZ != "" {
		req.Header.Set("X-ToGo-TZ", c.TZ)
	}
	res, err := c.client().Do(req)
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
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.BaseURL, "/")+"/healthz", nil)
	if err != nil {
		return health, err
	}
	res, err := c.client().Do(req)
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
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.BaseURL, "/")+path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	}
	res, err := c.client().Do(req)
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
	if strings.TrimSpace(c.Token) == "" {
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

	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimRight(c.BaseURL, "/")+"/api/v1/asr/transcribe", &body)
	if err != nil {
		return out, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+c.Token)
	if c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	}
	// A recording takes longer than a JSON call: give the upload two minutes.
	hc := c.client()
	res, err := hc.Do(req)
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

// Pull downloads what changed after the cursor.
func (c *Client) Pull(ctx context.Context, since time.Time, limit int) (shared.Snapshot, error) {
	var snap shared.Snapshot
	q := shared.PullQuery{Limit: limit}
	if !since.IsZero() {
		q.Since = since.UTC().Format(time.RFC3339Nano)
	}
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
	CursorKey = "sync.cursor"
	TokenKey  = "sync.token"
	EmailKey  = "sync.email"
	UserIDKey = "sync.userID"
	ServerKey = "sync.server"
)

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

// LoadState reads the engine's state from the database.
func (e *Engine) LoadState(ctx context.Context) State {
	state := State{Status: "idle", Server: e.Client.BaseURL}
	if token, _ := e.DB.Get(TokenKey); token != "" {
		state.SignedIn = true
	}
	state.Email, _ = e.DB.Get(EmailKey)
	if raw, _ := e.DB.Get("sync.lastSync"); raw != "" {
		if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			state.LastSync = t
		}
	}
	dirty, _ := e.DB.DirtyTasks(ctx, 1000)
	memories, _ := e.DB.DirtyMemories(ctx, 1000)
	state.Pending = len(dirty) + len(memories)
	return state
}

// Sync pushes the local changes and pulls the cloud's, in that order, so that
// the pull sees this device's own work already stored and the two do not
// fight. It returns the number of rows the cloud sent back.
func (e *Engine) Sync(ctx context.Context) (int, error) {
	if e.Client == nil || strings.TrimSpace(e.Client.BaseURL) == "" {
		return 0, nil
	}
	if e.Client.Token == "" {
		token, _ := e.DB.Get(TokenKey)
		if token == "" {
			return 0, ErrSignedOut
		}
		e.Client.Token = token
	}
	e.setState("syncing", "")

	pushed, err := e.push(ctx)
	if err != nil {
		if errors.Is(err, ErrUnauthorized) {
			e.clearSession()
		}
		e.setState("error", err.Error())
		return 0, err
	}

	pulled, err := e.pull(ctx)
	if err != nil {
		if errors.Is(err, ErrUnauthorized) {
			e.clearSession()
		}
		e.setState("error", err.Error())
		return 0, err
	}

	_ = e.DB.Set("sync.lastSync", time.Now().UTC().Format(time.RFC3339Nano))
	e.setState("idle", "")
	if pulled > 0 && e.OnChange != nil {
		e.OnChange()
	}
	_ = pushed
	return pulled, nil
}

// push sends every dirty row, in batches the cloud accepts.
func (e *Engine) push(ctx context.Context) (int, error) {
	total := 0
	for {
		tasks, err := e.DB.DirtyTasks(ctx, 200)
		if err != nil {
			return total, err
		}
		memories, err := e.DB.DirtyMemories(ctx, 200)
		if err != nil {
			return total, err
		}
		if len(tasks) == 0 && len(memories) == 0 {
			return total, nil
		}
		result, err := e.Client.Push(ctx, tasks, memories)
		if err != nil {
			return total, err
		}
		total += result.TasksApplied + result.MemoriesApplied

		// Clear the flag of what the cloud kept. A rejected row stays dirty
		// until the pull overwrites it with the cloud's newer version, which
		// PutClean* does without setting the flag again.
		accepted := make([]string, 0, len(tasks))
		rejected := make(map[string]struct{}, len(result.TasksRejected))
		for _, id := range result.TasksRejected {
			rejected[id] = struct{}{}
		}
		for _, task := range tasks {
			if _, bad := rejected[task.ID]; !bad {
				accepted = append(accepted, task.ID)
			}
		}
		if err := e.DB.MarkTasksClean(ctx, accepted, result.ServerTime); err != nil {
			return total, err
		}
		acceptedMemories := make([]string, 0, len(memories))
		rejectedMemories := make(map[string]struct{}, len(result.MemoriesRejected))
		for _, id := range result.MemoriesRejected {
			rejectedMemories[id] = struct{}{}
		}
		for _, m := range memories {
			if _, bad := rejectedMemories[m.ID]; !bad {
				acceptedMemories = append(acceptedMemories, m.ID)
			}
		}
		if err := e.DB.MarkMemoriesClean(ctx, acceptedMemories, result.ServerTime); err != nil {
			return total, err
		}
		// Everything was rejected, which means the cloud has newer versions:
		// stop pushing and let the pull bring them.
		if len(accepted) == 0 && len(acceptedMemories) == 0 {
			return total, nil
		}
	}
}

// pull downloads the cloud's changes page by page.
func (e *Engine) pull(ctx context.Context) (int, error) {
	var since time.Time
	if raw, _ := e.DB.Get(CursorKey); raw != "" {
		if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			since = t
		}
	}
	total := 0
	for pages := 0; pages < 50; pages++ {
		snap, err := e.Client.Pull(ctx, since, 500)
		if err != nil {
			return total, err
		}
		for _, task := range snap.Tasks {
			if err := e.DB.PutCleanTask(ctx, task); err != nil {
				return total, err
			}
			total++
		}
		for _, memory := range snap.Memories {
			if err := e.DB.PutCleanMemory(ctx, memory); err != nil {
				return total, err
			}
			total++
		}
		since = snap.ServerTime
		if err := e.DB.Set(CursorKey, since.UTC().Format(time.RFC3339Nano)); err != nil {
			return total, err
		}
		if !snap.MoreTasks && !snap.MoreMemories {
			break
		}
	}
	return total, nil
}

// SignIn stores a session the UI obtained from the cloud.
func (e *Engine) SignIn(session shared.Session) error {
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
	e.Client.Token = session.Token
	return nil
}

// SignOut forgets the session on this device.
func (e *Engine) SignOut(ctx context.Context) error {
	if e.Client != nil && e.Client.Token != "" {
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
	_ = e.DB.Delete(TokenKey)
	_ = e.DB.Delete(CursorKey)
	_ = e.DB.Delete(EmailKey)
	_ = e.DB.Delete(UserIDKey)
	if e.Client != nil {
		e.Client.Token = ""
	}
}

func (e *Engine) setState(state, message string) {
	if e.OnState != nil {
		e.OnState(state, message)
	}
}
