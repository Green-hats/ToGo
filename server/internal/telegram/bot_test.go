package telegram

import (
	"context"
	"errors"
	"testing"
	"time"

	"togo/server/internal/asr"
	"togo/server/internal/intake"
	"togo/server/internal/remind"
	"togo/server/store"
	"togo/shared"
)

type fakeAPI struct {
	updates []Update
	sent    []sentMsg
	files   map[string][]byte
	paths   map[string]string
	me      User
}

type sentMsg struct {
	chat int64
	text string
	rows [][]remind.Button
}

func (f *fakeAPI) GetMe(context.Context) (User, error) { return f.me, nil }

func (f *fakeAPI) GetUpdates(context.Context, int64, time.Duration) ([]Update, error) {
	out := f.updates
	f.updates = nil
	return out, nil
}

func (f *fakeAPI) SendMessage(_ context.Context, chatID int64, text string, rows [][]remind.Button) error {
	f.sent = append(f.sent, sentMsg{chat: chatID, text: text, rows: rows})
	return nil
}

func (f *fakeAPI) AnswerCallback(context.Context, string, string) error { return nil }

func (f *fakeAPI) FilePath(_ context.Context, id string) (string, error) {
	p, ok := f.paths[id]
	if !ok {
		return "", errors.New("missing file")
	}
	return p, nil
}

func (f *fakeAPI) Download(_ context.Context, path string) ([]byte, error) {
	b, ok := f.files[path]
	if !ok {
		return nil, errors.New("missing bytes")
	}
	return b, nil
}

type fakeASR struct {
	text string
	name string
}

func (f fakeASR) Transcribe(context.Context, []byte, string) (asr.Result, error) {
	return asr.Result{Text: f.text}, nil
}
func (f fakeASR) TranscribeNamed(_ context.Context, filename string, audio []byte, _ string) (asr.Result, error) {
	if filename == "" || len(audio) == 0 {
		return asr.Result{}, errors.New("empty")
	}
	return asr.Result{Text: f.text, Service: filename}, nil
}
func (f fakeASR) Name() string { return f.name }

func testBot(t *testing.T, api *fakeAPI, asrTrans intake.Transcriber) (*Bot, *store.Store) {
	t.Helper()
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	now := time.Date(2026, 3, 4, 1, 0, 0, 0, time.UTC) // 09:00 in Shanghai
	if err := db.CreateUser(context.Background(), store.User{
		ID: "u", Email: "a@b.c", PasswordHash: "h", CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetUserTZ(context.Background(), "u", "Asia/Shanghai"); err != nil {
		t.Fatal(err)
	}
	bot := &Bot{
		API:   api,
		Store: db,
		Intake: &intake.Service{
			Store: db,
			ASR:   asrTrans,
			Now:   func() time.Time { return now },
		},
		Now: func() time.Time { return now },
	}
	return bot, db
}

func TestUnlinkedChatIsIgnored(t *testing.T) {
	api := &fakeAPI{}
	bot, _ := testBot(t, api, nil)
	bot.handle(context.Background(), Update{
		UpdateID: 1,
		Message:  &Message{Chat: Chat{ID: 5, Type: "private"}, Text: "明天下午3点提醒我交作业"},
	})
	if len(api.sent) != 0 {
		t.Fatalf("unlinked chat got %d messages", len(api.sent))
	}
	tasks, _ := bot.Store.ListTasks(context.Background(), "u")
	if len(tasks) != 0 {
		t.Fatalf("tasks = %d", len(tasks))
	}
}

func TestLinkThenCreateAndCommands(t *testing.T) {
	api := &fakeAPI{me: User{Username: "togo_bot"}}
	bot, db := testBot(t, api, nil)
	now := bot.now()
	if err := db.CreateTelegramCode(context.Background(), "u", "abc", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	bot.handle(context.Background(), Update{
		UpdateID: 1,
		Message:  &Message{Chat: Chat{ID: 9, Type: "private"}, From: User{Username: "ada"}, Text: "/start abc"},
	})
	if len(api.sent) != 1 || !contains(api.sent[0].text, "已连接") {
		t.Fatalf("link reply = %#v", api.sent)
	}
	userID, ok, err := db.UserByTelegramChat(context.Background(), 9)
	if err != nil || !ok || userID != "u" {
		t.Fatalf("link = %q %v %v", userID, ok, err)
	}

	// A second /start with the spent code is ignored.
	before := len(api.sent)
	bot.handle(context.Background(), Update{
		UpdateID: 2,
		Message:  &Message{Chat: Chat{ID: 99, Type: "private"}, Text: "/start abc"},
	})
	if len(api.sent) != before {
		t.Fatal("expired code should be ignored")
	}

	bot.handle(context.Background(), Update{
		UpdateID: 3,
		Message:  &Message{Chat: Chat{ID: 9, Type: "private"}, Text: "明天下午3点交作业，提前半小时提醒我"},
	})
	tasks, err := db.ListTasks(context.Background(), "u")
	if err != nil || len(tasks) != 1 {
		t.Fatalf("tasks = %+v %v", tasks, err)
	}
	task := tasks[0]
	if task.Title != "交作业" || task.Source != shared.SourceTelegram || task.ID == "" || task.UpdatedAt.IsZero() {
		t.Fatalf("task = %+v", task)
	}
	loc, _ := time.LoadLocation("Asia/Shanghai")
	if got := task.DueAt.In(loc).Format("15:04"); got != "15:00" {
		t.Fatalf("due = %s", task.DueAt.In(loc))
	}
	if got := task.RemindAt.In(loc).Format("15:04"); got != "14:30" {
		t.Fatalf("remind = %s", task.RemindAt.In(loc))
	}
	reply := api.sent[len(api.sent)-1]
	if !contains(reply.text, "交作业") || !contains(reply.text, "截止") || !contains(reply.text, "提醒") {
		t.Fatalf("reply = %q", reply.text)
	}
	if len(reply.rows) != 1 || reply.rows[0][0].Text != "撤销" {
		t.Fatalf("buttons = %#v", reply.rows)
	}

	// Replaying the same update does not create a second task.
	bot.handle(context.Background(), Update{
		UpdateID: 3,
		Message:  &Message{Chat: Chat{ID: 9, Type: "private"}, Text: "明天下午3点交作业，提前半小时提醒我"},
	})
	tasks, _ = db.ListTasks(context.Background(), "u")
	if len(tasks) != 1 {
		t.Fatalf("replay created %d tasks", len(tasks))
	}

	bot.handle(context.Background(), Update{
		UpdateID: 4,
		Message:  &Message{Chat: Chat{ID: 9, Type: "private"}, Text: "有什么任务"},
	})
	if !contains(api.sent[len(api.sent)-1].text, "交作业") {
		t.Fatalf("list = %q", api.sent[len(api.sent)-1].text)
	}
	bot.handle(context.Background(), Update{
		UpdateID: 8,
		Message:  &Message{Chat: Chat{ID: 9, Type: "private"}, Text: "今天有什么"},
	})
	if !contains(api.sent[len(api.sent)-1].text, "没有待办") {
		t.Fatalf("today = %q", api.sent[len(api.sent)-1].text)
	}

	bot.handle(context.Background(), Update{
		UpdateID: 5,
		Message:  &Message{Chat: Chat{ID: 9, Type: "private"}, Text: "交作业那个做完了"},
	})
	got, err := db.TaskByID(context.Background(), "u", task.ID)
	if err != nil || !got.Done() {
		t.Fatalf("done = %+v %v", got, err)
	}

	// Pull sees the server-written row: updated_at is set, so a cursor from
	// before the create includes it.
	pulled, err := db.TasksSince(context.Background(), "u", time.Time{}, 10)
	if err != nil || len(pulled) != 1 || pulled[0].ID != task.ID {
		t.Fatalf("pull = %+v %v", pulled, err)
	}
}

func TestButtonsSnoozeUndoAndReschedule(t *testing.T) {
	api := &fakeAPI{}
	bot, db := testBot(t, api, nil)
	now := bot.now()
	if err := db.CreateTelegramCode(context.Background(), "u", "abc", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RedeemTelegramCode(context.Background(), "abc", 9, "ada", now); err != nil {
		t.Fatal(err)
	}
	due := time.Date(2026, 3, 4, 9, 0, 0, 0, time.FixedZone("CST", 8*3600))
	if _, err := db.UpsertTask(context.Background(), "u", shared.Task{
		ID: "t1", Title: "喝水", Status: shared.StatusOpen,
		RemindAt: due, RemindRepeat: shared.RepeatDaily, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	bot.handle(context.Background(), Update{UpdateID: 1, Callback: &CallbackQuery{
		ID: "q", Data: "snooze:t1", Message: Message{Chat: Chat{ID: 9, Type: "private"}},
	}})
	got, err := db.TaskByID(context.Background(), "u", "t1")
	if err != nil {
		t.Fatal(err)
	}
	if !got.RemindAt.Equal(now.Add(remind.SnoozeFor)) {
		t.Fatalf("snoozed to %s", got.RemindAt)
	}
	resume, err := db.TaskResume(context.Background(), "u", "t1")
	if err != nil || resume.IsZero() {
		t.Fatalf("resume = %s %v", resume, err)
	}

	bot.handle(context.Background(), Update{UpdateID: 2, Callback: &CallbackQuery{
		ID: "q2", Data: "time:t1", Message: Message{Chat: Chat{ID: 9, Type: "private"}},
	}})
	bot.handle(context.Background(), Update{UpdateID: 3, Message: &Message{
		Chat: Chat{ID: 9, Type: "private"}, Text: "明天下午4点",
	}})
	got, _ = db.TaskByID(context.Background(), "u", "t1")
	loc := time.FixedZone("CST", 8*3600)
	if got.DueAt.In(loc).Hour() != 16 {
		t.Fatalf("rescheduled due = %s", got.DueAt.In(loc))
	}

	bot.handle(context.Background(), Update{UpdateID: 4, Callback: &CallbackQuery{
		ID: "q3", Data: "undo:t1", Message: Message{Chat: Chat{ID: 9, Type: "private"}},
	}})
	got, _ = db.TaskByID(context.Background(), "u", "t1")
	if !got.Deleted() {
		t.Fatal("undo should tombstone the task")
	}
}

func TestVoiceCreatesTask(t *testing.T) {
	api := &fakeAPI{
		paths: map[string]string{"f1": "voice/note.oga"},
		files: map[string][]byte{"voice/note.oga": []byte("ogg")},
	}
	bot, db := testBot(t, api, fakeASR{text: "明天上午十点开会", name: "fake"})
	now := bot.now()
	if err := db.CreateTelegramCode(context.Background(), "u", "abc", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RedeemTelegramCode(context.Background(), "abc", 9, "", now); err != nil {
		t.Fatal(err)
	}
	bot.handle(context.Background(), Update{UpdateID: 1, Message: &Message{
		Chat:  Chat{ID: 9, Type: "private"},
		Voice: &Voice{FileID: "f1"},
	}})
	tasks, err := db.ListTasks(context.Background(), "u")
	if err != nil || len(tasks) != 1 || tasks[0].Title == "" {
		t.Fatalf("tasks = %+v %v", tasks, err)
	}
	if tasks[0].DueAt.IsZero() {
		t.Fatal("voice task has no due time")
	}
}

func TestStartCode(t *testing.T) {
	code, ok := startCode("/start@togo_bot abc")
	if !ok || code != "abc" {
		t.Fatalf("code = %q %v", code, ok)
	}
	if _, ok := startCode("/start"); ok {
		t.Fatal("a bare /start carries no code")
	}
	code, ok = startCode("/start abc")
	if !ok || code != "abc" {
		t.Fatalf("plain = %q %v", code, ok)
	}
}

func TestClientWireParsesGetMe(t *testing.T) {
	// The HTTP client is covered here so a mocked Bot API, not only the fake
	// interface, is what the link URL is built from.
	srv := newAPIServer(t, `{"ok":true,"result":{"id":1,"username":"togo_bot"}}`)
	c := NewClient("secret-token")
	c.Base = srv.URL
	user, err := c.GetMe(context.Background())
	if err != nil || user.Username != "togo_bot" {
		t.Fatalf("getMe = %+v %v", user, err)
	}
	if got := StartURL(user.Username, "abc"); got != "https://t.me/togo_bot?start=abc" {
		t.Fatalf("url = %s", got)
	}
}

func contains(s, part string) bool {
	return len(part) == 0 || (len(s) >= len(part) && indexOf(s, part) >= 0)
}

func indexOf(s, part string) int {
	for i := 0; i+len(part) <= len(s); i++ {
		if s[i:i+len(part)] == part {
			return i
		}
	}
	return -1
}
