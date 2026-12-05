package parser

import (
	"context"
	"testing"
	"time"

	"togo/shared"
)

func TestFallbackParsesChinese(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Skip("no tz database")
	}
	now := time.Date(2026, 3, 4, 9, 0, 0, 0, loc) // a Wednesday morning
	f := &Fallback{Now: func() time.Time { return now }, Location: loc}

	cases := []struct {
		text      string
		wantTitle string
		wantDue   string
		wantHigh  bool
		wantTags  []string
		wantList  string
	}{
		{text: "明天下午三点跟张总开会对一下预算 #工作", wantTitle: "跟张总开会对一下预算", wantDue: "2026-03-05T15:00:00+08:00", wantTags: []string{"工作"}},
		{text: "紧急 交周报 @工作", wantTitle: "交周报", wantHigh: true, wantList: "工作"},
		{text: "今晚八点吃药", wantTitle: "吃药", wantDue: "2026-03-04T20:00:00+08:00"},
		{text: "买牛奶", wantTitle: "买牛奶"},
		{text: "3月5日 上午10点 体检", wantTitle: "体检", wantDue: "2026-03-05T10:00:00+08:00"},
	}
	for _, c := range cases {
		result, err := f.Analyze(context.Background(), shared.AnalyzeRequest{Text: c.text, Now: now, TZ: "Asia/Shanghai"})
		if err != nil {
			t.Fatalf("%q: %v", c.text, err)
		}
		d := result.Drafts[0]
		if d.Title != c.wantTitle {
			t.Errorf("%q: title = %q, want %q", c.text, d.Title, c.wantTitle)
		}
		if c.wantDue != "" {
			if d.DueAt.IsZero() {
				t.Errorf("%q: no due time, want %s", c.text, c.wantDue)
			} else if got := d.DueAt.Format(time.RFC3339); got != c.wantDue {
				t.Errorf("%q: due = %s, want %s", c.text, got, c.wantDue)
			}
		} else if !d.DueAt.IsZero() {
			t.Errorf("%q: unexpected due %s", c.text, d.DueAt)
		}
		if c.wantHigh && d.Priority != shared.PriorityHigh {
			t.Errorf("%q: priority = %d, want high", c.text, d.Priority)
		}
		if c.wantList != "" && d.List != c.wantList {
			t.Errorf("%q: list = %q, want %q", c.text, d.List, c.wantList)
		}
		if len(c.wantTags) > 0 {
			if len(d.Tags) != len(c.wantTags) || d.Tags[0] != c.wantTags[0] {
				t.Errorf("%q: tags = %v, want %v", c.text, d.Tags, c.wantTags)
			}
		}
	}
}

func TestFallbackParsesReminders(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Skip("no tz database")
	}
	now := time.Date(2026, 3, 4, 9, 0, 0, 0, loc) // Wednesday
	f := &Fallback{Now: func() time.Time { return now }, Location: loc}

	cases := []struct {
		text   string
		title  string
		due    string
		remind string
		repeat string
	}{
		{
			text: "明天下午3点提醒我交作业", title: "交作业",
			due: "2026-03-05T15:00:00+08:00", remind: "2026-03-05T15:00:00+08:00",
		},
		{
			text: "明天下午3点交作业，提前半小时提醒我", title: "交作业",
			due: "2026-03-05T15:00:00+08:00", remind: "2026-03-05T14:30:00+08:00",
		},
		{
			text: "remind me at 9am", title: "Reminder",
			due: "2026-03-04T09:00:00+08:00", remind: "2026-03-04T09:00:00+08:00",
		},
		{
			text: "每天早上9点提醒我喝水", title: "喝水",
			due: "2026-03-04T09:00:00+08:00", remind: "2026-03-04T09:00:00+08:00",
			repeat: shared.RepeatDaily,
		},
		{
			text: "每周五提醒我写周报", title: "写周报",
			due: "2026-03-06T09:00:00+08:00", remind: "2026-03-06T09:00:00+08:00",
			repeat: shared.RepeatWeekly,
		},
		{
			text: "明天交作业，今天下午3点提醒我", title: "交作业",
			due: "2026-03-05T23:59:00+08:00", remind: "2026-03-04T15:00:00+08:00",
		},
	}
	for _, c := range cases {
		result, err := f.Analyze(context.Background(), shared.AnalyzeRequest{Text: c.text, Now: now, TZ: "Asia/Shanghai"})
		if err != nil {
			t.Fatalf("%q: %v", c.text, err)
		}
		d := result.Drafts[0]
		if d.Title != c.title {
			t.Errorf("%q: title = %q, want %q", c.text, d.Title, c.title)
		}
		if got := d.DueAt.In(loc).Format(time.RFC3339); got != c.due {
			t.Errorf("%q: due = %s, want %s", c.text, got, c.due)
		}
		if got := d.RemindAt.In(loc).Format(time.RFC3339); got != c.remind {
			t.Errorf("%q: remind = %s, want %s", c.text, got, c.remind)
		}
		if d.RemindRepeat != c.repeat {
			t.Errorf("%q: repeat = %q, want %q", c.text, d.RemindRepeat, c.repeat)
		}
	}
}

func TestFallbackWeekdays(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Skip("no tz database")
	}
	// Saturday. This week is Mon Nov 30–Sun Dec 6. Next Friday is Dec 11.
	// The old rule read "下周五" as "下周" (+7 days, Dec 12) and left "五交周报".
	saturday := time.Date(2026, 12, 5, 18, 0, 0, 0, loc)
	friday := time.Date(2026, 12, 4, 10, 0, 0, 0, loc)
	wednesday := time.Date(2026, 3, 4, 9, 0, 0, 0, loc)

	cases := []struct {
		now   time.Time
		text  string
		title string
		due   string
	}{
		{saturday, "下周五交周报", "交周报", "2026-12-11"},
		{saturday, "下星期五交周报", "交周报", "2026-12-11"},
		{saturday, "下礼拜五交周报", "交周报", "2026-12-11"},
		{saturday, "下个周五交周报", "交周报", "2026-12-11"},
		{saturday, "本周五交周报", "交周报", "2026-12-04"},
		{saturday, "这周五交周报", "交周报", "2026-12-04"},
		{saturday, "这个星期五交周报", "交周报", "2026-12-04"},
		{saturday, "周五交周报", "交周报", "2026-12-11"},
		{saturday, "礼拜五交周报", "交周报", "2026-12-11"},
		{saturday, "星期五交周报", "交周报", "2026-12-11"},
		{saturday, "下周一开会", "开会", "2026-12-07"},
		{saturday, "本周日休息", "休息", "2026-12-06"},
		{friday, "下周五交周报", "交周报", "2026-12-11"},
		{friday, "本周五交周报", "交周报", "2026-12-04"},
		{friday, "周五交周报", "交周报", "2026-12-04"},
		{wednesday, "下周五交周报", "交周报", "2026-03-13"},
		{wednesday, "本周五交周报", "交周报", "2026-03-06"},
		{wednesday, "周五行周报", "行周报", "2026-03-06"},
	}
	for _, c := range cases {
		f := &Fallback{Now: func() time.Time { return c.now }, Location: loc}
		result, err := f.Analyze(context.Background(), shared.AnalyzeRequest{Text: c.text, Now: c.now, TZ: "Asia/Shanghai"})
		if err != nil {
			t.Fatalf("%s %q: %v", c.now.Format("2006-01-02"), c.text, err)
		}
		d := result.Drafts[0]
		if d.Title != c.title {
			t.Errorf("%s %q: title = %q, want %q", c.now.Format("2006-01-02"), c.text, d.Title, c.title)
		}
		if got := d.DueAt.In(loc).Format("2006-01-02"); got != c.due {
			t.Errorf("%s %q: due = %s, want %s", c.now.Format("2006-01-02"), c.text, got, c.due)
		}
	}
}

func TestStripScheduleWords(t *testing.T) {
	if got := StripScheduleWords("下周五交周报"); got != "交周报" {
		t.Fatalf("got %q", got)
	}
	if got := StripScheduleWords("五交周报"); got != "五交周报" {
		t.Fatalf("a bare leftover digit is not a weekday phrase, got %q", got)
	}
}

func TestFallbackEmptyText(t *testing.T) {
	f := NewFallback(time.UTC)
	if _, err := f.Analyze(context.Background(), shared.AnalyzeRequest{Text: "   "}); err == nil {
		t.Fatal("expected an error for empty text")
	}
}
