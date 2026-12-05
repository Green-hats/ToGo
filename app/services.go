package main

import (
	"context"
	"errors"
	"log"
	"os"
	"time"

	"github.com/egoist/mygo"

	syncpkg "togo/app/internal/sync"
	"togo/app/internal/wav"
	"togo/shared"
)

// ---- Events the Go side sends to the page ----

// TasksChanged tells every window that the list changed: the count is there so
// that a tray or a Dock badge can show it without asking.
var TasksChanged = mygo.NewEvent[int]("tasks-changed")

// SyncStatus is a change of the sync engine's state.
type SyncStatus struct {
	// State is "idle", "syncing", "error" or "offline".
	State string `json:"state"`
	// Message explains it when it is not idle.
	Message string `json:"message,omitempty"`
}

// SyncState carries the engine's state to the page.
var SyncState = mygo.NewEvent[SyncStatus]("sync-state")

// ReminderNotice is a reminder the page shows when the system notification
// API is not available. The Go side emits it once per occurrence.
type ReminderNotice struct {
	Title  string `json:"title"`
	Body   string `json:"body"`
	TaskID string `json:"taskId"`
}

// ReminderDue is the web-notification fallback for a due reminder.
var ReminderDue = mygo.NewEvent[ReminderNotice]("reminder-due")

// TranscriptResult is what speech recognition produced.
type TranscriptResult struct {
	// Text is what was said.
	Text string `json:"text"`
	// Seconds is how long the recording runs.
	Seconds float64 `json:"seconds"`
	// Service names the recognizer that answered.
	Service string `json:"service,omitempty"`
}

// ---- The cloud service: sign-in, sync, and the AI calls that need a token ----

// Cloud is the service the page calls for everything that touches the network:
// the account, the sync engine, and the AI calls that need the server's key.
type Cloud struct {
	store *Store
}

// AuthState is what the settings screen shows about the account.
type AuthState struct {
	// SignedIn says the device holds a token.
	SignedIn bool `json:"signedIn"`
	// Email is the account, when signed in.
	Email string `json:"email,omitempty"`
	// Server is the cloud's address, or "" for local-only.
	Server string `json:"server,omitempty"`
	// Status is the engine's last state.
	Status string `json:"status"`
	// Message explains the status.
	Message string `json:"message,omitempty"`
	// LastSync is when sync last succeeded.
	LastSync time.Time `json:"lastSync,omitzero"`
	// Pending counts the changes not yet pushed.
	Pending int `json:"pending"`
	// AI says the cloud has a model; ASR says it can transcribe.
	AI  bool `json:"ai"`
	ASR bool `json:"asr"`
}

// State returns the account and sync state, and asks the cloud what it can do.
func (c *Cloud) State(ctx context.Context) AuthState {
	engine := c.store.eng
	local := engine.LoadState(ctx)
	state := AuthState{
		SignedIn: local.SignedIn,
		Email:    local.Email,
		Server:   local.Server,
		Status:   local.Status,
		LastSync: local.LastSync,
		Pending:  local.Pending,
	}
	if local.Server != "" {
		// The health check tells whether the deployment has a model and a
		// recognizer, which decides whether the app offers the buttons.
		if health, err := engine.Client.Health(ctx); err == nil {
			state.AI = health.AI
			state.ASR = health.ASR
		}
	}
	return state
}

// Register creates an account on the configured cloud and signs in.
func (c *Cloud) Register(ctx context.Context, email, password, name string) (AuthState, error) {
	engine := c.store.eng
	base := engine.Client.URL()
	if base == "" {
		return AuthState{}, errors.New("先在设置里填写服务器地址")
	}
	gen := engine.Generation()
	session, err := engine.Client.Register(ctx, shared.RegisterRequest{
		Email: email, Password: password, Name: name,
	})
	if err != nil {
		return AuthState{}, err
	}
	if err := engine.SignInOn(session, gen, base); err != nil {
		return AuthState{}, err
	}
	return c.afterSignIn(ctx)
}

// Login signs in to an existing account.
func (c *Cloud) Login(ctx context.Context, email, password string) (AuthState, error) {
	engine := c.store.eng
	base := engine.Client.URL()
	if base == "" {
		return AuthState{}, errors.New("先在设置里填写服务器地址")
	}
	gen := engine.Generation()
	host, _ := os.Hostname()
	session, err := engine.Client.Login(ctx, shared.LoginRequest{
		Email: email, Password: password, Device: "ToGo · " + host,
	})
	if err != nil {
		return AuthState{}, err
	}
	if err := engine.SignInOn(session, gen, base); err != nil {
		return AuthState{}, err
	}
	return c.afterSignIn(ctx)
}

// afterSignIn runs the first sync after a session has been stored.
func (c *Cloud) afterSignIn(ctx context.Context) (AuthState, error) {
	// The first sync uploads what this device already had, which is how a
	// list made offline before signing in reaches the cloud.
	vctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if _, err := c.store.eng.Sync(vctx); err != nil && !errors.Is(err, syncpkg.ErrSignedOut) {
		// A failed first sync is not a failed sign-in: the changes wait in
		// the outbox and the next tick sends them.
		log.Printf("togo: first sync: %v", err)
	}
	TasksChanged.Broadcast(mustCount(c.store.db))
	return c.State(ctx), nil
}

// Logout signs the device out and forgets the token.
func (c *Cloud) Logout(ctx context.Context) (AuthState, error) {
	if err := c.store.eng.SignOut(ctx); err != nil {
		return AuthState{}, err
	}
	return c.State(ctx), nil
}

// Sync pushes and pulls now, and returns the state afterwards.
func (c *Cloud) Sync(ctx context.Context) (AuthState, error) {
	engine := c.store.eng
	if engine.Client.URL() == "" {
		return AuthState{}, errors.New("没有配置服务器，这个设备只在本地工作")
	}
	if !engine.LoadState(ctx).SignedIn {
		return AuthState{}, errors.New("先登录才能同步")
	}
	sctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	_, err := engine.Sync(sctx)
	state := c.State(ctx)
	if err != nil {
		return state, err
	}
	return state, nil
}

// TelegramConnect asks the cloud for a one-time Telegram deep link.
func (c *Cloud) TelegramConnect(ctx context.Context) (shared.TelegramStatus, error) {
	if !c.store.SignedIn() {
		return shared.TelegramStatus{}, errors.New("先登录才能连接 Telegram")
	}
	return c.store.eng.Client.TelegramConnect(ctx)
}

// TelegramStatus reports whether the account is linked to a chat.
func (c *Cloud) TelegramStatus(ctx context.Context) (shared.TelegramStatus, error) {
	if !c.store.SignedIn() {
		return shared.TelegramStatus{}, nil
	}
	return c.store.eng.Client.TelegramStatus(ctx)
}

// TelegramDisconnect forgets the linked chat.
func (c *Cloud) TelegramDisconnect(ctx context.Context) error {
	if !c.store.SignedIn() {
		return errors.New("还没有登录")
	}
	return c.store.eng.Client.TelegramDisconnect(ctx)
}

// TestServer asks a cloud whether it is up and what it can do, without saving
// the address or touching the signed-in session. It uses the same rules as
// SaveSettings, then calls GET /healthz.
func (c *Cloud) TestServer(ctx context.Context, baseURL string) (shared.Health, error) {
	normalized, err := normalizeServerURL(baseURL)
	if err != nil {
		return shared.Health{}, err
	}
	if normalized == "" {
		return shared.Health{}, errors.New("先填写服务器地址")
	}
	client := &syncpkg.Client{BaseURL: normalized, UserAgent: "ToGo/" + version()}
	return client.Health(ctx)
}

// ---- Speech ----

// Voice is the service the page calls to turn a recording into words.
//
// The page records, converts the audio to 16 kHz PCM and sends it in chunks
// through a Source; this side assembles a WAV and uploads it to the cloud's
// recognizer. Keeping the microphone in the page means the app needs no audio
// driver of its own, and the system's own permission prompt guards it.
type Voice struct {
	store *Store
}

// Transcribe assembles a recording and returns what was said.
//
// It takes the samples as a Source of base64 chunks or JSON number arrays, the
// two forms the page produces. Nothing here blocks the main thread: a bound
// method runs on its own goroutine.
func (v *Voice) Transcribe(ctx context.Context, language string, samples *mygo.Source[string]) (TranscriptResult, error) {
	if !v.store.SignedIn() {
		return TranscriptResult{}, errors.New("语音识别需要登录服务器")
	}
	var pcm []byte
	chunks := 0
	for chunk, err := range samples.Values() {
		if err != nil {
			return TranscriptResult{}, err
		}
		decoded, err := wav.DecodeBase64Samples(chunk)
		if err != nil {
			return TranscriptResult{}, err
		}
		pcm = append(pcm, decoded...)
		chunks++
		if len(pcm) > wav.MaxBytes {
			return TranscriptResult{}, errors.New("录音太长了，最多两分钟")
		}
	}
	if chunks == 0 || len(pcm) == 0 {
		return TranscriptResult{}, errors.New("没有录到声音")
	}
	seconds := wav.Duration(pcm, wav.SampleRate)
	if seconds < 0.4 {
		return TranscriptResult{}, errors.New("录音太短了")
	}
	file, err := wav.Encode(pcm, wav.SampleRate)
	if err != nil {
		return TranscriptResult{}, err
	}

	uctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	result, err := v.store.eng.Client.Transcribe(uctx, file, language)
	if err != nil {
		return TranscriptResult{}, err
	}
	out := TranscriptResult{Text: result.Text, Seconds: seconds, Service: result.Service}
	return out, nil
}

// Available reports whether the app can transcribe, which decides whether the
// page shows the microphone.
func (v *Voice) Available(ctx context.Context) bool {
	if !v.store.SignedIn() {
		return false
	}
	health, err := v.store.eng.Client.Health(ctx)
	return err == nil && health.ASR
}

// ---- Reminders ----
