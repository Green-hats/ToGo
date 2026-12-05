package telegram

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"togo/parser"
	"togo/server/internal/auth"
	"togo/server/internal/intake"
	"togo/server/internal/remind"
	"togo/server/store"
	"togo/shared"
)

// API is the slice of the Bot API the bot uses. Tests substitute a fake.
type API interface {
	GetMe(ctx context.Context) (User, error)
	GetUpdates(ctx context.Context, offset int64, timeout time.Duration) ([]Update, error)
	SendMessage(ctx context.Context, chatID int64, text string, rows [][]remind.Button) error
	AnswerCallback(ctx context.Context, id, text string) error
	FilePath(ctx context.Context, fileID string) (string, error)
	Download(ctx context.Context, filePath string) ([]byte, error)
}

// Bot reads updates and acts on linked chats. Every other chat is ignored,
// including a /start that does not carry a live link code.
type Bot struct {
	API         API
	Store       *store.Store
	Intake      *intake.Service
	PollTimeout time.Duration
	Now         func() time.Time
	Log         *slog.Logger
	username    string
}

// Run polls until ctx is cancelled.
func (b *Bot) Run(ctx context.Context) {
	b.rememberUsername(ctx)
	offset := b.loadOffset(ctx)
	timeout := b.PollTimeout
	if timeout <= 0 {
		timeout = 25 * time.Second
	}
	for {
		if ctx.Err() != nil {
			return
		}
		updates, err := b.API.GetUpdates(ctx, offset, timeout)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			b.log().Warn("telegram poll", "err", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
			continue
		}
		for _, update := range updates {
			if update.UpdateID+1 > offset {
				offset = update.UpdateID + 1
			}
			b.handle(ctx, update)
			_ = b.Store.SetMeta(ctx, offsetKey, itoa(offset))
		}
	}
}

const offsetKey = "telegram.offset"
const usernameKey = "telegram.bot"

func (b *Bot) handle(ctx context.Context, update Update) {
	seen, err := b.Store.SeenUpdate(ctx, update.UpdateID, b.now())
	if err != nil {
		b.log().Warn("telegram update", "err", err)
		return
	}
	if seen {
		return
	}
	defer func() {
		if v := recover(); v != nil {
			b.log().Error("telegram update panic", "panic", v)
		}
	}()
	switch {
	case update.Callback != nil:
		b.onCallback(ctx, update.Callback)
	case update.Message != nil:
		b.onMessage(ctx, update.Message)
	}
}

func (b *Bot) onMessage(ctx context.Context, msg *Message) {
	if msg.Chat.Type != "" && msg.Chat.Type != "private" {
		return
	}
	text := strings.TrimSpace(msg.Text)
	if code, ok := startCode(text); ok {
		b.link(ctx, msg, code)
		return
	}
	userID, ok, err := b.Store.UserByTelegramChat(ctx, msg.Chat.ID)
	if err != nil {
		b.log().Warn("telegram chat", "err", err)
		return
	}
	if !ok {
		return
	}
	if msg.Voice != nil || msg.Audio != nil {
		b.onVoice(ctx, msg, userID)
		return
	}
	if text == "" {
		return
	}
	if pending, ok, err := b.Store.TakePending(ctx, msg.Chat.ID, b.now()); err == nil && ok && pending.Action == "reschedule" {
		b.reschedule(ctx, msg.Chat.ID, userID, pending.TaskID, text)
		return
	}
	b.dispatch(ctx, msg.Chat.ID, userID, text)
}

func (b *Bot) link(ctx context.Context, msg *Message, code string) {
	username := msg.From.Username
	if username == "" {
		username = msg.Chat.Username
	}
	userID, err := b.Store.RedeemTelegramCode(ctx, code, msg.Chat.ID, username, b.now())
	if err != nil {
		// A wrong or expired code is not a linked chat. Ignore it.
		return
	}
	_ = userID
	_ = b.API.SendMessage(ctx, msg.Chat.ID, "已连接 ToGo。直接发一句话，我会记成任务。\n例如：明天下午3点交作业，提前半小时提醒我\n/today 今天 · /list 未完成", nil)
}

func (b *Bot) onVoice(ctx context.Context, msg *Message, userID string) {
	voice := msg.Voice
	if voice == nil {
		voice = msg.Audio
	}
	filePath, err := b.API.FilePath(ctx, voice.FileID)
	if err != nil {
		_ = b.API.SendMessage(ctx, msg.Chat.ID, "没有取到这段语音。", nil)
		return
	}
	audio, err := b.API.Download(ctx, filePath)
	if err != nil {
		_ = b.API.SendMessage(ctx, msg.Chat.ID, "没有下载到这段语音。", nil)
		return
	}
	text, err := b.Intake.Transcribe(ctx, userID, FileName(filePath), audio)
	if err != nil {
		_ = b.API.SendMessage(ctx, msg.Chat.ID, speechError(err), nil)
		return
	}
	b.dispatch(ctx, msg.Chat.ID, userID, text)
}

func (b *Bot) dispatch(ctx context.Context, chatID int64, userID, text string) {
	kind, query := classify(text)
	switch kind {
	case kindHelp:
		_ = b.API.SendMessage(ctx, chatID, helpText, nil)
	case kindCancel:
		_ = b.API.SendMessage(ctx, chatID, "好。", nil)
	case kindToday:
		b.replyList(ctx, chatID, userID, true)
	case kindOpen:
		b.replyList(ctx, chatID, userID, false)
	case kindDone:
		b.replyMutate(ctx, chatID, userID, query, true)
	case kindDelete:
		b.replyMutate(ctx, chatID, userID, query, false)
	default:
		b.replyCreate(ctx, chatID, userID, text)
	}
}

func (b *Bot) replyCreate(ctx context.Context, chatID int64, userID, text string) {
	tz, _ := b.Store.UserTZ(ctx, userID)
	result, err := b.Intake.Save(ctx, userID, text, tz)
	if err != nil {
		if errors.Is(err, intake.ErrNoTask) {
			_ = b.API.SendMessage(ctx, chatID, "没看懂要记成什么。可以说「明天下午3点交作业，提前半小时提醒我」。", nil)
			return
		}
		b.log().Warn("telegram create", "err", err)
		_ = b.API.SendMessage(ctx, chatID, "没能记下，过一会儿再试。", nil)
		return
	}
	loc := b.location(ctx, userID)
	now := b.now()
	var buf strings.Builder
	if len(result.Tasks) == 1 {
		buf.WriteString("已添加\n")
	} else {
		buf.WriteString("已添加 ")
		buf.WriteString(itoa(int64(len(result.Tasks))))
		buf.WriteString(" 个任务\n")
	}
	var rows [][]remind.Button
	for _, task := range result.Tasks {
		buf.WriteString(remind.DescribeTask(task, now, loc))
		buf.WriteByte('\n')
		rows = append(rows, []remind.Button{
			{Text: "撤销", Data: "undo:" + task.ID},
			{Text: "完成", Data: "done:" + task.ID},
			{Text: "改时间", Data: "time:" + task.ID},
		})
	}
	if result.Note != "" {
		buf.WriteString("\n")
		buf.WriteString(result.Note)
	}
	_ = b.API.SendMessage(ctx, chatID, strings.TrimSpace(buf.String()), rows)
}

func (b *Bot) replyList(ctx context.Context, chatID int64, userID string, todayOnly bool) {
	tasks, err := b.Store.ListTasks(ctx, userID)
	if err != nil {
		b.log().Warn("telegram list", "err", err)
		return
	}
	loc := b.location(ctx, userID)
	now := b.now()
	var lines []string
	for _, task := range tasks {
		if task.Done() || task.Deleted() {
			continue
		}
		if todayOnly && !dueToday(task, now, loc) {
			continue
		}
		line := "· " + task.Title
		if !task.DueAt.IsZero() {
			line += " · " + remind.When(task.DueAt, now, loc)
		} else if !task.RemindAt.IsZero() {
			line += " · 提醒 " + remind.When(task.RemindAt, now, loc)
		}
		lines = append(lines, line)
		if len(lines) == 15 {
			break
		}
	}
	title := "未完成"
	if todayOnly {
		title = "今天"
	}
	if len(lines) == 0 {
		if todayOnly {
			_ = b.API.SendMessage(ctx, chatID, "今天没有待办。", nil)
		} else {
			_ = b.API.SendMessage(ctx, chatID, "没有未完成的任务。", nil)
		}
		return
	}
	_ = b.API.SendMessage(ctx, chatID, title+"\n"+strings.Join(lines, "\n"), nil)
}

func (b *Bot) replyMutate(ctx context.Context, chatID int64, userID, query string, done bool) {
	tasks, err := b.Store.ListTasks(ctx, userID)
	if err != nil {
		return
	}
	hits := matchTasks(tasks, query)
	verb := "删除"
	action := "undo"
	if done {
		verb = "完成"
		action = "done"
	}
	if len(hits) == 0 {
		_ = b.API.SendMessage(ctx, chatID, "没有找到要"+verb+"的任务。", nil)
		return
	}
	if len(hits) > 1 && strings.TrimSpace(query) != "" {
		var rows [][]remind.Button
		var lines []string
		for i, task := range hits {
			if i == 5 {
				break
			}
			lines = append(lines, "· "+task.Title)
			rows = append(rows, []remind.Button{{Text: verb + " " + shorten(task.Title, 16), Data: action + ":" + task.ID}})
		}
		_ = b.API.SendMessage(ctx, chatID, "哪一个？\n"+strings.Join(lines, "\n"), rows)
		return
	}
	if done {
		b.markDone(ctx, chatID, userID, hits[0].ID)
		return
	}
	b.markDeleted(ctx, chatID, userID, hits[0].ID)
}

func (b *Bot) onCallback(ctx context.Context, q *CallbackQuery) {
	chatID := q.Message.Chat.ID
	if chatID == 0 {
		chatID = q.From.ID
	}
	userID, ok, err := b.Store.UserByTelegramChat(ctx, chatID)
	if err != nil || !ok {
		_ = b.API.AnswerCallback(ctx, q.ID, "")
		return
	}
	action, id, ok := strings.Cut(q.Data, ":")
	if !ok || id == "" {
		_ = b.API.AnswerCallback(ctx, q.ID, "")
		return
	}
	switch action {
	case "done":
		b.markDone(ctx, chatID, userID, id)
		_ = b.API.AnswerCallback(ctx, q.ID, "已完成")
	case "undo":
		b.markDeleted(ctx, chatID, userID, id)
		_ = b.API.AnswerCallback(ctx, q.ID, "已撤销")
	case "snooze":
		b.snooze(ctx, chatID, userID, id)
		_ = b.API.AnswerCallback(ctx, q.ID, "30 分钟后再提醒")
	case "time":
		expires := b.now().Add(10 * time.Minute)
		_ = b.Store.SetPending(ctx, store.Pending{ChatID: chatID, UserID: userID, Action: "reschedule", TaskID: id, ExpiresAt: expires})
		_ = b.API.AnswerCallback(ctx, q.ID, "")
		_ = b.API.SendMessage(ctx, chatID, "回复一个新的时间，例如「明天下午4点」。说「取消」作罢。", nil)
	default:
		_ = b.API.AnswerCallback(ctx, q.ID, "")
	}
}

func (b *Bot) markDone(ctx context.Context, chatID int64, userID, id string) {
	task, err := b.Store.TaskByID(ctx, userID, id)
	if err != nil || task.Deleted() {
		_ = b.API.SendMessage(ctx, chatID, "这个任务已经不在了。", nil)
		return
	}
	now := newerThan(b.now(), task.UpdatedAt)
	task.Status = shared.StatusDone
	task.DoneAt = now
	task.UpdatedAt = now
	if _, err := b.Store.UpsertTask(ctx, userID, task); err != nil {
		b.log().Warn("telegram done", "err", err)
		return
	}
	_ = b.API.SendMessage(ctx, chatID, "已完成："+task.Title, nil)
}

func (b *Bot) markDeleted(ctx context.Context, chatID int64, userID, id string) {
	task, err := b.Store.TaskByID(ctx, userID, id)
	if err != nil || task.Deleted() {
		_ = b.API.SendMessage(ctx, chatID, "这个任务已经不在了。", nil)
		return
	}
	now := newerThan(b.now(), task.UpdatedAt)
	task.DeletedAt = now
	task.UpdatedAt = now
	if _, err := b.Store.UpsertTask(ctx, userID, task); err != nil {
		b.log().Warn("telegram delete", "err", err)
		return
	}
	_ = b.API.SendMessage(ctx, chatID, "已删除："+task.Title, nil)
}

func (b *Bot) snooze(ctx context.Context, chatID int64, userID, id string) {
	task, err := b.Store.TaskByID(ctx, userID, id)
	if err != nil || task.Deleted() || task.Done() {
		_ = b.API.SendMessage(ctx, chatID, "这个任务已经不在了。", nil)
		return
	}
	now := b.now()
	loc := b.location(ctx, userID)
	resume, _ := b.Store.TaskResume(ctx, userID, id)
	if task.RemindAt.IsZero() {
		task.RemindAt = now
	}
	next, nextResume := remind.PlanSnooze(task.RemindAt, resume, task.RemindRepeat, now, loc)
	if err := b.Store.SnoozeReminder(ctx, userID, id, next, nextResume, now); err != nil {
		_ = b.API.SendMessage(ctx, chatID, "没能改提醒时间。", nil)
		return
	}
	_ = b.API.SendMessage(ctx, chatID, "好，"+remind.When(next, now, loc)+"再提醒你："+task.Title, nil)
}

func (b *Bot) reschedule(ctx context.Context, chatID int64, userID, taskID, text string) {
	if kind, _ := classify(text); kind == kindCancel {
		_ = b.API.SendMessage(ctx, chatID, "好，时间没改。", nil)
		return
	}
	loc := b.location(ctx, userID)
	now := b.now()
	result, err := parser.NewFallback(loc).Analyze(ctx, shared.AnalyzeRequest{Text: text, Now: now, TZ: loc.String()})
	if err != nil || len(result.Drafts) == 0 {
		_ = b.API.SendMessage(ctx, chatID, "没看懂时间。再说一次，例如「明天下午4点」，或者说「取消」。", nil)
		_ = b.Store.SetPending(ctx, store.Pending{ChatID: chatID, UserID: userID, Action: "reschedule", TaskID: taskID, ExpiresAt: now.Add(10 * time.Minute)})
		return
	}
	when := result.Drafts[0].RemindAt
	if when.IsZero() {
		when = result.Drafts[0].DueAt
	}
	if when.IsZero() {
		_ = b.API.SendMessage(ctx, chatID, "没看懂时间。再说一次，例如「明天下午4点」，或者说「取消」。", nil)
		_ = b.Store.SetPending(ctx, store.Pending{ChatID: chatID, UserID: userID, Action: "reschedule", TaskID: taskID, ExpiresAt: now.Add(10 * time.Minute)})
		return
	}
	task, err := b.Store.TaskByID(ctx, userID, taskID)
	if err != nil || task.Deleted() {
		_ = b.API.SendMessage(ctx, chatID, "这个任务已经不在了。", nil)
		return
	}
	task.DueAt = when
	if !task.RemindAt.IsZero() || !result.Drafts[0].RemindAt.IsZero() {
		task.RemindAt = when
	}
	if result.Drafts[0].RemindRepeat != "" {
		task.RemindRepeat = result.Drafts[0].RemindRepeat
	}
	task.UpdatedAt = newerThan(now, task.UpdatedAt)
	if _, err := b.Store.UpsertTask(ctx, userID, task); err != nil {
		return
	}
	_ = b.API.SendMessage(ctx, chatID, "已改到 "+remind.When(when, now, loc)+"："+task.Title, nil)
}

func (b *Bot) location(ctx context.Context, userID string) *time.Location {
	tz, err := b.Store.UserTZ(ctx, userID)
	if err != nil || tz == "" {
		return time.UTC
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return time.UTC
	}
	return loc
}

func (b *Bot) rememberUsername(ctx context.Context) {
	if b.API == nil {
		return
	}
	user, err := b.API.GetMe(ctx)
	if err != nil {
		b.log().Warn("telegram getMe", "err", err)
		return
	}
	if user.Username != "" {
		b.username = user.Username
		_ = b.Store.SetMeta(ctx, usernameKey, user.Username)
	}
}

func (b *Bot) loadOffset(ctx context.Context) int64 {
	raw, err := b.Store.Meta(ctx, offsetKey)
	if err != nil || raw == "" {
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

func (b *Bot) now() time.Time {
	if b.Now != nil {
		return b.Now().UTC()
	}
	return time.Now().UTC()
}

func (b *Bot) log() *slog.Logger {
	if b.Log != nil {
		return b.Log
	}
	return slog.Default()
}

func startCode(text string) (string, bool) {
	fields := strings.Fields(text)
	if len(fields) < 2 {
		return "", false
	}
	cmd := strings.ToLower(fields[0])
	// "/start@togo_bot <code>" is how Telegram delivers a deep link in a group
	// or when the client includes the bot name. The payload is the next field.
	if at := strings.IndexByte(cmd, '@'); at >= 0 {
		cmd = cmd[:at]
	}
	if cmd != "/start" {
		return "", false
	}
	return fields[1], true
}

func dueToday(task shared.Task, now time.Time, loc *time.Location) bool {
	if task.DueAt.IsZero() && task.RemindAt.IsZero() {
		return false
	}
	today := time.Date(now.In(loc).Year(), now.In(loc).Month(), now.In(loc).Day(), 0, 0, 0, 0, loc)
	next := today.AddDate(0, 0, 1)
	inDay := func(t time.Time) bool {
		if t.IsZero() {
			return false
		}
		lt := t.In(loc)
		return !lt.Before(today) && lt.Before(next)
	}
	if inDay(task.DueAt) || inDay(task.RemindAt) {
		return true
	}
	// Overdue still belongs to "today": it is waiting.
	if !task.DueAt.IsZero() && task.DueAt.Before(now) {
		return true
	}
	return false
}

func matchTasks(tasks []shared.Task, query string) []shared.Task {
	query = strings.TrimSpace(query)
	var open []shared.Task
	for _, task := range tasks {
		if task.Deleted() || task.Done() {
			continue
		}
		open = append(open, task)
	}
	if query == "" {
		if len(open) == 1 {
			return open
		}
		return nil
	}
	var hits []shared.Task
	for _, task := range open {
		if strings.Contains(task.Title, query) || strings.Contains(query, task.Title) {
			hits = append(hits, task)
		}
	}
	return hits
}

func shorten(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func speechError(err error) string {
	if errors.Is(err, intake.ErrNoSpeech) {
		return "语音识别还没配置。"
	}
	if errors.Is(err, intake.ErrQuota) {
		return "今天的语音次数用完了。"
	}
	return "没有听清这段语音。"
}

// newerThan is a timestamp that last-writer-wins will accept. Two actions in
// the same millisecond, or a client clock that ran ahead, must still move
// updated_at forward or the write is dropped.
func newerThan(now, prev time.Time) time.Time {
	now = now.UTC()
	if !prev.IsZero() && !now.After(prev) {
		return prev.UTC().Add(time.Millisecond)
	}
	return now
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

const helpText = "直接发一句话，我会记成任务。语音也可以。\n/today 今天\n/list 未完成\n/done 关键词\n/delete 关键词"

// NewLinkCode is a one-time start payload. It is URL-safe and short enough
// for Telegram's 64-character limit.
func NewLinkCode() string { return auth.NewID(8) }
