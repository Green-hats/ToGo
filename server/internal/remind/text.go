// Package remind decides when a reminder is due and what the Telegram
// message says. Sending is someone else's job: this package only describes
// the message, so a test can read it without a bot.
package remind

import (
	"context"
	"fmt"
	"strings"
	"time"

	"togo/shared"
)

// Button is one inline button. Data is the callback payload, at most 64 bytes.
type Button struct {
	Text string
	Data string
}

// Message is one outbound Telegram message.
type Message struct {
	Text string
	Rows [][]Button
}

// Sender delivers a message to a chat.
type Sender interface {
	Send(ctx context.Context, chatID int64, msg Message) error
}

// When writes a time the way the messages say it: "明天 15:04", in loc.
func When(t, now time.Time, loc *time.Location) string {
	if t.IsZero() {
		return ""
	}
	if loc == nil {
		loc = time.UTC
	}
	lt := t.In(loc)
	nt := now.In(loc)
	day := time.Date(lt.Year(), lt.Month(), lt.Day(), 0, 0, 0, 0, loc)
	today := time.Date(nt.Year(), nt.Month(), nt.Day(), 0, 0, 0, 0, loc)
	label := fmt.Sprintf("%d月%d日", lt.Month(), lt.Day())
	switch day.Sub(today) {
	case 0:
		label = "今天"
	case 24 * time.Hour:
		label = "明天"
	case 48 * time.Hour:
		label = "后天"
	case -24 * time.Hour:
		label = "昨天"
	}
	// 23:59 is the rules' stand-in for "that day, no clock".
	if lt.Hour() == 23 && lt.Minute() == 59 {
		return label
	}
	return label + " " + lt.Format("15:04")
}

// Compose is the reminder the bot sends when a task comes due.
func Compose(task shared.Task, now time.Time, loc *time.Location) Message {
	var b strings.Builder
	fmt.Fprintf(&b, "该去做了：%s", task.Title)
	if !task.DueAt.IsZero() {
		fmt.Fprintf(&b, "\n截止：%s", When(task.DueAt, now, loc))
	}
	switch task.RemindRepeat {
	case shared.RepeatDaily:
		b.WriteString("\n每天")
	case shared.RepeatWeekly:
		b.WriteString("\n每周")
	}
	return Message{
		Text: b.String(),
		Rows: [][]Button{{
			{Text: "完成", Data: "done:" + task.ID},
			{Text: "稍后提醒", Data: "snooze:" + task.ID},
		}},
	}
}

// DescribeTask is one task in a reply: title, due, reminder.
func DescribeTask(task shared.Task, now time.Time, loc *time.Location) string {
	var b strings.Builder
	b.WriteString("· ")
	b.WriteString(task.Title)
	if !task.DueAt.IsZero() {
		b.WriteString("\n  截止 ")
		b.WriteString(When(task.DueAt, now, loc))
	}
	if !task.RemindAt.IsZero() {
		b.WriteString("\n  提醒 ")
		b.WriteString(When(task.RemindAt, now, loc))
		switch task.RemindRepeat {
		case shared.RepeatDaily:
			b.WriteString(" · 每天")
		case shared.RepeatWeekly:
			b.WriteString(" · 每周")
		}
	}
	return b.String()
}
