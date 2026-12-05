package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/egoist/mygo"

	stdmutex "sync"

	"togo/app/internal/local"
	syncpkg "togo/app/internal/sync"
	"togo/parser"
	"togo/shared"
)

// Store is the service the page calls to read and change the task list.
//
// It owns the local database and the sync engine, and it is the only place
// that writes: every method here saves first and lets sync follow, so the app
// works offline and the cloud catches up whenever it can.
type Store struct {
	db  *local.DB
	eng *syncpkg.Engine

	mu      stdmutex.Mutex
	cfg     Settings
	syncing bool
}

// Settings is what the user configures: where the cloud is, and how the app
// behaves when nobody said otherwise.
type Settings struct {
	// Server is the cloud's address, "" for local-only.
	Server string `json:"server,omitempty"`
	// SyncSeconds is how often the app syncs in the background, 0 to turn it
	// off.
	SyncSeconds int `json:"syncSeconds"`
	// DefaultList is what a new task joins when the user does not choose.
	DefaultList string `json:"defaultList,omitempty"`
	// ReminderMinutes is how long before a due time to remind, 0 for at the
	// time.
	ReminderMinutes int `json:"reminderMinutes"`
	// Locale is the language the app speaks to the AI, such as "zh-Hans".
	Locale string `json:"locale,omitempty"`
	// TimeZone is the IANA zone the page reports, such as "Asia/Shanghai".
	// Reminders are stored in UTC and stepped in this zone.
	TimeZone string `json:"timeZone,omitempty"`
}

// defaultSettings is the app's behaviour before the user changes anything.
func defaultSettings() Settings {
	return Settings{SyncSeconds: 60, Locale: "zh-Hans", ReminderMinutes: 0}
}

// SettingsKey is where the settings live in the database.
const SettingsKey = "app.settings"

// newStore opens the database, loads the settings and returns the service.
func newStore(path string) (*Store, error) {
	db, err := local.Open(path)
	if err != nil {
		return nil, err
	}
	s := &Store{db: db, cfg: defaultSettings()}
	if raw, err := db.Get(SettingsKey); err == nil && raw != "" {
		_ = json.Unmarshal([]byte(raw), &s.cfg)
	}
	token, _ := db.Get(syncpkg.TokenKey)
	s.eng = &syncpkg.Engine{
		DB: db,
		Client: &syncpkg.Client{
			BaseURL:   s.cfg.Server,
			Token:     token,
			UserAgent: "ToGo/" + mygo.App.Version(),
			TZ:        s.cfg.TimeZone,
		},
		OnChange: func() { TasksChanged.Broadcast(mustCount(s.db)) },
		OnState: func(state, message string) {
			SyncState.Broadcast(SyncStatus{State: state, Message: message})
		},
	}
	return s, nil
}

// versioned is the app's version, for the about panel and the user agent.
func version() string {
	if v := mygo.App.Version(); v != "" {
		return v
	}
	return "dev"
}

// mustCount counts the live tasks for the change event, which tolerates an
// error because the event only refreshes the UI.
func mustCount(db *local.DB) int {
	n, err := db.CountTasks(context.Background())
	if err != nil {
		return 0
	}
	return n
}

// ---- Settings ----

// GetSettings returns the app's settings.
func (s *Store) GetSettings() Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

// errBadServerURL is what the settings screen shows for an address the app
// cannot call.
var errBadServerURL = errors.New("服务器地址需要是 http 或 https，例如 https://togo.example.com")

// normalizeServerURL turns what the user typed into a cloud address.
//
// An empty string stays empty: the app then works only on this device, which
// is the default. A host without a scheme is treated as https. A trailing
// slash is removed so the client can append /healthz and /api/v1/... The host
// is lowercased so the same server typed two ways does not look like a change.
func normalizeServerURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if strings.ContainsAny(raw, " \t\r\n\\") {
		return "", errBadServerURL
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() == "" {
		return "", errBadServerURL
	}
	scheme := strings.ToLower(parsed.Scheme)
	if (scheme != "http" && scheme != "https") || parsed.User != nil {
		return "", errBadServerURL
	}
	parsed.Scheme = scheme
	parsed.Host = strings.ToLower(parsed.Host)
	parsed.Fragment = ""
	parsed.RawQuery = ""
	parsed.Opaque = ""
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	parsed.RawPath = ""
	return parsed.String(), nil
}

// SaveSettings stores the settings and, when the cloud address changed, points
// the sync engine at it.
//
// A different address drops the session (token, account, cursor, last sync)
// before the new address is published. Local tasks stay, including dirty
// ones: this database is the user's copy, and deleting it would throw away
// work that exists only here. Dirty rows upload after the next sign-in. Clean
// rows are not pushed again unless the user edits them, so switching between
// two populated servers can leave both histories side by side, merged by id.
func (s *Store) SaveSettings(cfg Settings) (Settings, error) {
	server, err := normalizeServerURL(cfg.Server)
	if err != nil {
		return Settings{}, err
	}
	cfg.Server = server
	if cfg.SyncSeconds < 0 {
		cfg.SyncSeconds = 0
	}
	if cfg.Locale == "" {
		cfg.Locale = "zh-Hans"
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return Settings{}, err
	}
	body := string(raw)
	save := func(changed bool) error {
		if !changed {
			return s.db.Set(SettingsKey, body)
		}
		return s.db.ReplaceMeta(map[string]string{SettingsKey: body}, syncpkg.SessionMetaKeys())
	}
	if s.eng == nil || s.eng.Client == nil {
		if err := save(false); err != nil {
			return Settings{}, err
		}
	} else if err := s.eng.SwitchServer(cfg.Server, save); err != nil {
		return Settings{}, err
	}
	s.mu.Lock()
	s.cfg = cfg
	s.mu.Unlock()
	if s.eng != nil && s.eng.Client != nil && cfg.TimeZone != "" {
		s.eng.Client.SetTZ(cfg.TimeZone)
	}
	return cfg, nil
}

// SetTimeZone records the zone the page resolved, and sends it on the next
// sync so the server steps repeating reminders in that zone.
func (s *Store) SetTimeZone(tz string) error {
	tz = strings.TrimSpace(tz)
	if tz == "" {
		return nil
	}
	if _, err := time.LoadLocation(tz); err != nil {
		return nil
	}
	s.mu.Lock()
	if s.cfg.TimeZone == tz {
		s.mu.Unlock()
		if s.eng != nil && s.eng.Client != nil {
			s.eng.Client.SetTZ(tz)
		}
		return nil
	}
	s.cfg.TimeZone = tz
	cfg := s.cfg
	s.mu.Unlock()
	if s.eng != nil && s.eng.Client != nil {
		s.eng.Client.SetTZ(tz)
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	return s.db.Set(SettingsKey, string(raw))
}

// ---- Tasks ----

// List returns the live tasks, newest due first, decorated for the UI.
func (s *Store) List(ctx context.Context) ([]TaskView, error) {
	tasks, err := s.db.Tasks(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	out := make([]TaskView, 0, len(tasks))
	for _, task := range tasks {
		out = append(out, viewFor(task, now))
	}
	return out, nil
}

// Create adds a task and returns it.
func (s *Store) Create(ctx context.Context, in TaskInput) (TaskView, error) {
	now := s.db.Now()
	task := shared.Task{
		ID:        newID(),
		Status:    shared.StatusOpen,
		Source:    shared.SourceManual,
		CreatedAt: now,
		List:      s.GetSettings().DefaultList,
	}
	if in.List != "" {
		task.List = in.List
	}
	if err := in.apply(&task, now); err != nil {
		return TaskView{}, err
	}
	if err := s.db.PutTask(ctx, task); err != nil {
		return TaskView{}, err
	}
	s.afterChange()
	return viewFor(task, now), nil
}

// Update changes a task.
func (s *Store) Update(ctx context.Context, in TaskInput) (TaskView, error) {
	if strings.TrimSpace(in.ID) == "" {
		return TaskView{}, errors.New("缺少任务 id")
	}
	task, err := s.db.Task(ctx, in.ID)
	if err != nil {
		return TaskView{}, errors.New("这个任务已经不在了")
	}
	now := s.db.Now()
	if err := in.apply(&task, now); err != nil {
		return TaskView{}, err
	}
	if err := s.db.PutTask(ctx, task); err != nil {
		return TaskView{}, err
	}
	s.afterChange()
	return viewFor(task, now), nil
}

// SetStatus moves a task to a status, which is what the board's columns and
// the checkboxes call.
func (s *Store) SetStatus(ctx context.Context, id string, status string) (TaskView, error) {
	task, err := s.db.Task(ctx, id)
	if err != nil {
		return TaskView{}, errors.New("这个任务已经不在了")
	}
	now := s.db.Now()
	task.Status = shared.ParseStatus(status)
	if task.Status == shared.StatusDone {
		task.DoneAt = now
	} else {
		task.DoneAt = time.Time{}
	}
	task.UpdatedAt = now
	if err := s.db.PutTask(ctx, task); err != nil {
		return TaskView{}, err
	}
	s.afterChange()
	return viewFor(task, now), nil
}

// Toggle flips a task between open and done, which the list's checkbox does.
func (s *Store) Toggle(ctx context.Context, id string) (TaskView, error) {
	task, err := s.db.Task(ctx, id)
	if err != nil {
		return TaskView{}, errors.New("这个任务已经不在了")
	}
	if task.Done() {
		return s.SetStatus(ctx, id, string(shared.StatusOpen))
	}
	return s.SetStatus(ctx, id, string(shared.StatusDone))
}

// Delete removes a task: a tombstone that sync carries to every device.
func (s *Store) Delete(ctx context.Context, id string) error {
	task, err := s.db.Task(ctx, id)
	if err != nil {
		return errors.New("这个任务已经不在了")
	}
	now := s.db.Now()
	task.DeletedAt = now
	task.UpdatedAt = now
	if err := s.db.PutTask(ctx, task); err != nil {
		return err
	}
	s.afterChange()
	return nil
}

// Restore undoes a deletion, which the undo action after a delete uses.
func (s *Store) Restore(ctx context.Context, id string) error {
	task, err := s.db.Task(ctx, id)
	if err != nil {
		return errors.New("这个任务已经不在了")
	}
	now := s.db.Now()
	task.DeletedAt = time.Time{}
	task.UpdatedAt = now
	if err := s.db.PutTask(ctx, task); err != nil {
		return err
	}
	s.afterChange()
	return nil
}

// Lists returns the lists in use, plus the default one.
func (s *Store) Lists(ctx context.Context) ([]string, error) {
	return s.db.Lists(ctx)
}

// Tags returns the tags in use.
func (s *Store) Tags(ctx context.Context) ([]string, error) {
	return s.db.Tags(ctx)
}

// MemoryView is a memory as the page shows it.
type MemoryView struct {
	ID        string   `json:"id"`
	Kind      string   `json:"kind"`
	Text      string   `json:"text"`
	Tags      []string `json:"tags,omitempty"`
	Pinned    bool     `json:"pinned"`
	CreatedAt string   `json:"createdAt"`
	UpdatedAt string   `json:"updatedAt"`
}

// Memories returns what the assistant remembers about the user.
func (s *Store) Memories(ctx context.Context) ([]MemoryView, error) {
	memories, err := s.db.Memories(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]MemoryView, 0, len(memories))
	for _, m := range memories {
		out = append(out, MemoryView{
			ID: m.ID, Kind: string(m.Kind), Text: m.Text, Tags: m.Tags, Pinned: m.Pinned,
			CreatedAt: timeString(m.CreatedAt), UpdatedAt: timeString(m.UpdatedAt),
		})
	}
	return out, nil
}

// SaveMemory creates or changes a memory.
func (s *Store) SaveMemory(ctx context.Context, in MemoryInput) (MemoryView, error) {
	text := strings.TrimSpace(in.Text)
	if text == "" {
		return MemoryView{}, errors.New("记忆不能是空的")
	}
	kind := shared.MemoryKind(in.Kind)
	if !kind.Valid() {
		kind = shared.MemoryFact
	}
	now := s.db.Now()
	memory := shared.Memory{ID: in.ID, CreatedAt: now}
	if in.ID != "" {
		existing, err := s.db.Memory(ctx, in.ID)
		if err == nil {
			memory = existing
		}
	}
	if memory.ID == "" {
		memory.ID = newID()
	}
	memory.Kind = kind
	memory.Text = text
	memory.Tags = shared.NormalizeTags(in.Tags)
	memory.Pinned = in.Pinned
	memory.UpdatedAt = now
	if err := s.db.PutMemory(ctx, memory); err != nil {
		return MemoryView{}, err
	}
	s.afterChange()
	return MemoryView{
		ID: memory.ID, Kind: string(memory.Kind), Text: memory.Text, Tags: memory.Tags,
		Pinned: memory.Pinned, CreatedAt: timeString(memory.CreatedAt), UpdatedAt: timeString(memory.UpdatedAt),
	}, nil
}

// DeleteMemory forgets a memory, as a tombstone that sync carries.
func (s *Store) DeleteMemory(ctx context.Context, id string) error {
	memory, err := s.db.Memory(ctx, id)
	if err != nil {
		return errors.New("这条记忆已经不在了")
	}
	now := s.db.Now()
	memory.DeletedAt = now
	memory.UpdatedAt = now
	if err := s.db.PutMemory(ctx, memory); err != nil {
		return err
	}
	s.afterChange()
	return nil
}

// afterChange tells the page that the list changed and asks sync to run.
func (s *Store) afterChange() {
	TasksChanged.Broadcast(mustCount(s.db))
	s.requestSync()
}

// ---- Drafts, from text or speech ----

// Parse turns words into drafts, through the cloud's model when the app is
// signed in, and through the local rules when it is not.
//
// Nothing is saved: the page shows the drafts for the user to confirm, which is
// what keeps a hallucinated task out of the list.
func (s *Store) Parse(ctx context.Context, text string) (shared.AnalyzeResult, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return shared.AnalyzeResult{}, errors.New("先写点什么，或者按麦克风说话")
	}
	tz := s.GetSettings().TimeZone
	if tz == "" {
		tz = localZone()
	}
	req := shared.AnalyzeRequest{
		Text:   text,
		Now:    time.Now(),
		TZ:     tz,
		Locale: s.GetSettings().Locale,
		Source: "text",
	}
	if lists, err := s.db.Lists(ctx); err == nil {
		req.Lists = lists
	}
	if tags, err := s.db.Tags(ctx); err == nil {
		req.Tags = tags
	}
	memories, err := s.db.Memories(ctx)
	if err != nil {
		return shared.AnalyzeResult{}, err
	}
	req.Memories = parser.SelectMemories(memories, text, 20)

	if s.SignedIn() {
		if result, err := s.eng.Client.Analyze(ctx, req); err == nil {
			return result, nil
		} else if !errors.Is(err, syncpkg.ErrUnauthorized) {
			// The cloud's model is better, but a failed call should not lose
			// the user's words: parse them here and say so.
			result, fallbackErr := localParse(req)
			if fallbackErr == nil {
				result.Reply = "云端 AI 暂时不可用，这是本机规则的解析结果。"
				return result, nil
			}
			return shared.AnalyzeResult{}, err
		}
	}
	return localParse(req)
}

// CreateDrafts saves the drafts the user accepted, and remembers what the
// analysis learned, which is what makes the memory grow.
func (s *Store) CreateDrafts(ctx context.Context, drafts []shared.Draft, memories []shared.MemoryCandidate) ([]TaskView, error) {
	now := s.db.Now()
	out := make([]TaskView, 0, len(drafts))
	for _, draft := range drafts {
		draft.Normalize()
		if draft.Title == "" {
			continue
		}
		task := shared.Task{
			ID:           newID(),
			Title:        draft.Title,
			Notes:        draft.Notes,
			Status:       draft.Status,
			Priority:     draft.Priority,
			DueAt:        draft.DueAt,
			RemindAt:     draft.RemindAt,
			RemindRepeat: draft.RemindRepeat,
			Tags:         draft.Tags,
			List:         draft.List,
			Source:       draft.Source,
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		if task.List == "" {
			task.List = s.GetSettings().DefaultList
		}
		if task.Source == "" {
			task.Source = shared.SourceAI
		}
		if task.Status == shared.StatusDone {
			task.DoneAt = now
		}
		if err := s.db.PutTask(ctx, task); err != nil {
			return out, err
		}
		out = append(out, viewFor(task, now))
	}
	for _, candidate := range memories {
		if candidate.Empty() {
			continue
		}
		kind := candidate.Kind
		if !kind.Valid() {
			kind = shared.MemoryFact
		}
		memory := shared.Memory{
			ID:        newID(),
			Kind:      kind,
			Text:      candidate.Text,
			Tags:      shared.NormalizeTags(candidate.Tags),
			Pinned:    candidate.Pinned,
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := s.db.PutMemory(ctx, memory); err != nil {
			return out, err
		}
	}
	if len(out) > 0 || len(memories) > 0 {
		s.afterChange()
	}
	return out, nil
}

// rules is the parser the app falls back on. It is the same package the cloud
// uses, so the fallback behaves the same online and off.
var rules = parser.NewFallback(time.Local)

// localParse runs the rule-based parser, which the app keeps for offline use.
func localParse(req shared.AnalyzeRequest) (shared.AnalyzeResult, error) {
	return rules.Analyze(context.Background(), req)
}

// ---- ID and zone helpers ----

// newID makes a task's identifier: random, sortable by creation, and unique
// across devices without asking the cloud.
func newID() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		// A duplicate identifier would merge two tasks; failing loudly is
		// better than a silent overwrite.
		panic(fmt.Sprintf("togo: no entropy for an id: %v", err))
	}
	return hex.EncodeToString(raw[:])
}

// localZone names the machine's time zone, which the AI needs to resolve
// "明天下午三点".
func localZone() string {
	if tz := os.Getenv("TZ"); tz != "" {
		return tz
	}
	if name, _ := time.Now().Zone(); name != "" {
		return name
	}
	return "Asia/Shanghai"
}
