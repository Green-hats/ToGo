package parser

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"togo/shared"
)

func TestParseResultFencedJSON(t *testing.T) {
	now := time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC)
	req := shared.AnalyzeRequest{Text: "明天下午三点跟张总开会 #工作", Now: now}

	answer := "好的，解析如下：\n```json\n" + `{
	  "drafts": [{
	    "title": "跟张总开会",
	    "dueAt": "2026-03-05T15:00:00+08:00",
	    "priority": 3,
	    "tags": ["工作","会议","工作"],
	    "confidence": 0.92,
	    "rationale": "明天是 3 月 5 日"
	  }],
	  "memories": [{"kind":"preference","text":"重要会议提前提醒","tags":["会议"]}],
	  "reply": ""
	}` + "\n```\n以上。"

	result, err := ParseResult(answer, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Drafts) != 1 {
		t.Fatalf("drafts = %d", len(result.Drafts))
	}
	d := result.Drafts[0]
	if d.Title != "跟张总开会" {
		t.Fatalf("title = %q", d.Title)
	}
	if d.Priority != shared.PriorityHigh {
		t.Fatalf("priority = %d", d.Priority)
	}
	if len(d.Tags) != 2 {
		t.Fatalf("tags = %v", d.Tags)
	}
	if _, ok := map[string]bool{"工作": true, "会议": true}[d.Tags[0]]; !ok {
		t.Fatalf("tags = %v, want 工作 and 会议 once each", d.Tags)
	}
	if d.Status != shared.StatusOpen {
		t.Fatalf("status = %q", d.Status)
	}
	if d.Raw != req.Text || d.Source != "ai" {
		t.Fatalf("raw = %q, source = %q", d.Raw, d.Source)
	}
	if d.DueAt.IsZero() || d.DueAt.UTC().Format(time.RFC3339) != "2026-03-05T07:00:00Z" {
		t.Fatalf("due = %v", d.DueAt)
	}
	if len(result.Memories) != 1 || result.Memories[0].Kind != shared.MemoryPreference {
		t.Fatalf("memories = %+v", result.Memories)
	}
}

func TestParseResultRejectsGarbage(t *testing.T) {
	if _, err := ParseResult("I could not understand that.", shared.AnalyzeRequest{Text: "x"}); err == nil {
		t.Fatal("expected an error for an answer without JSON")
	}
	if _, err := ParseResult(`{"drafts": []}`, shared.AnalyzeRequest{Text: "x"}); err == nil {
		t.Fatal("expected an error when no draft has a title")
	}
}

func TestParseResultStripsWeekdayFromTitle(t *testing.T) {
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	result, err := ParseResult(`{"drafts":[{"title":"下周五交周报","dueAt":"2026-12-11T15:59:00Z"}]}`, shared.AnalyzeRequest{Text: "下周五交周报", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if result.Drafts[0].Title != "交周报" {
		t.Fatalf("title = %q", result.Drafts[0].Title)
	}
	if result.Drafts[0].DueAt.IsZero() {
		t.Fatal("due was dropped")
	}
}

func TestParseResultDropsAbsurdDates(t *testing.T) {
	now := time.Now()
	result, err := ParseResult(`{"drafts":[{"title":"老任务","dueAt":"1970-01-02T00:00:00Z"}]}`, shared.AnalyzeRequest{Text: "老任务", Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Drafts[0].DueAt.IsZero() {
		t.Fatalf("a date from 1970 should be dropped, got %v", result.Drafts[0].DueAt)
	}
}

func TestSystemPromptCarriesContext(t *testing.T) {
	now := time.Date(2026, 3, 4, 9, 30, 0, 0, time.UTC)
	req := shared.AnalyzeRequest{
		Text:   "明天下午三点交周报",
		Now:    now,
		TZ:     "Asia/Shanghai",
		Locale: "zh-Hans",
		Lists:  []string{"工作"},
		Tags:   []string{"周报"},
		Memories: []shared.Memory{
			{ID: "1", Kind: shared.MemoryPreference, Text: "任务默认上午十点提醒", Pinned: true},
			{ID: "2", Kind: shared.MemoryFact, Text: "在杭州工作", Tags: []string{"工作"}},
		},
		Source: "voice",
	}
	prompt := SystemPrompt(req)
	for _, want := range []string{"2026-03-04 17:30:00", "Asia/Shanghai", "任务默认上午十点提醒", "在杭州工作", "用户已有的清单：工作", "语音识别", "下周五", "交周报"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt misses %q:\n%s", want, prompt)
		}
	}
	user := UserPrompt(req)
	if !strings.Contains(user, "明天下午三点交周报") || !strings.Contains(user, "JSON") {
		t.Fatalf("user prompt = %s", user)
	}
}

func TestSelectMemories(t *testing.T) {
	memories := []shared.Memory{
		{ID: "p", Text: "总是提醒我重要的事", Pinned: true},
		{ID: "a", Text: "周末不安排工作", Tags: []string{"工作"}},
		{ID: "b", Text: "喜欢用番茄钟"},
		{ID: "c", Text: "已删除的记忆", DeletedAt: time.Now()},
	}
	got := SelectMemories(memories, "明天要交工作周报", 3)
	if len(got) != 3 {
		t.Fatalf("got %d memories", len(got))
	}
	if got[0].ID != "p" {
		t.Fatalf("pinned memories should come first, got %q", got[0].ID)
	}
	if got[1].ID != "a" {
		t.Fatalf("a memory tagged 工作 should be relevant, got %q", got[1].ID)
	}
	for _, m := range got {
		if m.Deleted() {
			t.Fatal("a deleted memory should never be selected")
		}
	}
}

func TestExtractJSON(t *testing.T) {
	cases := map[string]string{
		`{"a":1}`:                     `{"a":1}`,
		"```json\n{\"a\":1}\n```":     `{"a":1}`,
		"prelude {\"a\":1} epilogue":  `{"a":1}`,
		"```\n{\"a\":{\"b\":2}}\n```": `{"a":{"b":2}}`,
		"no json here":                "",
	}
	for in, want := range cases {
		if got := extractJSON(in); got != want {
			t.Fatalf("extractJSON(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseResultWithMultipleDrafts(t *testing.T) {
	raw, err := json.Marshal(map[string]any{
		"drafts": []map[string]any{
			{"title": "买牛奶", "priority": 3},
			{"title": "交电费", "status": "doing", "priority": 2},
			{"title": "  "},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := ParseResult(string(raw), shared.AnalyzeRequest{Text: "买牛奶，交电费"})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Drafts) != 2 {
		t.Fatalf("drafts = %d, an empty title should be dropped", len(result.Drafts))
	}
	if result.Drafts[1].Status != shared.StatusDoing || result.Drafts[1].Priority != shared.PriorityMedium {
		t.Fatalf("draft = %+v", result.Drafts[1])
	}
}
