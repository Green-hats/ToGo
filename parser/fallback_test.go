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

func TestFallbackEmptyText(t *testing.T) {
	f := NewFallback(time.UTC)
	if _, err := f.Analyze(context.Background(), shared.AnalyzeRequest{Text: "   "}); err == nil {
		t.Fatal("expected an error for empty text")
	}
}
