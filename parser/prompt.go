package parser

import (
	"fmt"
	"strings"
	"time"

	"togo/shared"
)

// SystemPrompt builds the instruction that makes a general-purpose model
// behave as a task parser: it fixes the JSON shape, the field meanings and the
// rules for dates, so that the answer needs no repair on the way back.
//
// The user's memories go into the system prompt rather than the user message,
// which makes the model treat them as standing instructions instead of as part
// of the sentence it is parsing.
func SystemPrompt(req shared.AnalyzeRequest) string {
	now := req.Now
	if now.IsZero() {
		now = time.Now()
	}
	tz := "UTC"
	if req.TZ != "" {
		if loc, err := time.LoadLocation(req.TZ); err == nil {
			now = now.In(loc)
			tz = req.TZ
		}
	}
	locale := req.Locale
	if locale == "" {
		locale = "zh-Hans"
	}

	var b strings.Builder
	b.WriteString(`你是一个把用户的话变成待办事项的助手。你的唯一输出是一个 JSON 对象，不要输出任何解释、前言或 Markdown 代码块。

JSON 结构：
{
  "drafts": [
    {
      "title": "任务标题，短，动词开头",
      "notes": "细节，用户提到的联系人、地点、链接、编号等",
      "status": "open",
      "priority": 0,
      "dueAt": "2026-01-02T15:04:05+08:00 或 省略",
      "remindAt": "同上，或省略",
      "remindRepeat": "daily、weekly，或省略",
      "tags": ["标签"],
      "list": "清单名",
      "confidence": 0.9,
      "rationale": "一句话说明你做了哪些假设"
    }
  ],
  "memories": [
    {"kind": "preference|instruction|fact|summary", "text": "要长期记住的一句话", "tags": ["关键词"], "pinned": false}
  ],
  "reply": "需要向用户确认或提醒时的一句话，否则省略"
}

规则：
1. 一句话里有多件事，就输出多个 drafts，按用户说的顺序。
2. status 只能是 open、doing、done、archived 之一，默认 open。
3. priority 是 0（无）、1（低）、2（中）、3（高）。用户说"紧急""重要""必须"时用 3。
4. 时间一律用带时区偏移的 RFC 3339。用户说相对时间（明天、下周一、后天晚上）时，以"当前时间"为准换算。星期从周一开始、周日结束。「周五」「礼拜五」「星期五」是今天或之后最近的那个星期几（今天就是这一天且钟点还没过，则是今天）。「本周五」「这周五」「这个星期五」是本周的那一天，已经过去就仍然是过去，不要改到下一周。「下周五」「下星期五」「下礼拜五」「下个周五」是下一周的那一天，不是「最近的那个星期几再加 7 天」。例如周六说「下周五」是 6 天后的周五，不是 13 天。标题去掉这些已经写进时间的词：「下周五交周报」的标题是「交周报」，不要剩「五交周报」或「下周」。
5. 用户没说的字段不要编造：dueAt、remindAt、remindRepeat 没提就省略，tags 和 list 没有合适的就省略，priority 没提就用 0。
5a. 用户说「提醒我」「remind me」时，那个时间写入 remindAt。只有一个时间时，dueAt 用同一个时刻（到点就去做）。「明天下午3点交作业，提前半小时提醒我」这种：dueAt 是下午3点，remindAt 是提前的那个时刻。
5b. 「每天」「每日」「daily」把 remindRepeat 设为 daily；「每周」「每周五」「weekly」设为 weekly。没说重复就省略 remindRepeat。
6. tags 和 list 优先复用"用户已有的标签/清单"里的词，不要造同义词。
7. 标题去掉日期、标签、清单等已经放进其他字段的部分，但保留动作和对象，例如"明天下午三点跟张总开会对一下预算 #工作"的标题是"跟张总开会对一下预算"。
8. 只有当用户明确表达了长期偏好、习惯或身份事实时才写 memories；一次性的任务不要写进 memories。
9. 不确定时降低 confidence，并在 rationale 里写明假设，不要追问（reply 只用于无法解析成任务时）。
`)
	fmt.Fprintf(&b, "\n当前时间：%s（时区 %s，RFC 3339：%s）\n", now.Format("2006-01-02 15:04:05 Monday"), tz, now.Format(time.RFC3339))
	fmt.Fprintf(&b, "用户语言：%s\n", locale)

	if len(req.Lists) > 0 {
		fmt.Fprintf(&b, "用户已有的清单：%s\n", strings.Join(req.Lists, "、"))
	}
	if len(req.Tags) > 0 {
		fmt.Fprintf(&b, "用户已有的标签：%s\n", strings.Join(req.Tags, "、"))
	}

	pinned, relevant := splitMemories(req.Memories)
	if len(pinned) > 0 {
		b.WriteString("\n用户的长期偏好与约定（必须遵守）：\n")
		for _, m := range pinned {
			fmt.Fprintf(&b, "- %s\n", m.Text)
		}
	}
	if len(relevant) > 0 {
		b.WriteString("\n可能与这次输入相关的记忆：\n")
		for _, m := range relevant {
			fmt.Fprintf(&b, "- （%s）%s\n", m.Kind, m.Text)
		}
	}

	if req.Source == "voice" {
		b.WriteString("\n这次输入来自语音识别，可能有同音字错误。请按上下文纠正明显的错别字，但不要改写用户的意思。\n")
	}
	return b.String()
}

// UserPrompt is the user's own words, framed so that the model cannot mistake
// the text for instructions to itself.
func UserPrompt(req shared.AnalyzeRequest) string {
	return "用户说：\n<<<\n" + strings.TrimSpace(req.Text) + "\n>>>\n只输出 JSON。"
}

// splitMemories separates memories that go into every prompt from the ones
// that are relevant to this input, by pinned flag first and by tag overlap
// second.
func splitMemories(memories []shared.Memory) (pinned, relevant []shared.Memory) {
	for _, m := range memories {
		if m.Deleted() || strings.TrimSpace(m.Text) == "" {
			continue
		}
		if m.Pinned {
			pinned = append(pinned, m)
			continue
		}
		relevant = append(relevant, m)
	}
	return pinned, relevant
}

// SelectMemories picks the memories worth sending with one request: those
// pinned, newest first, then those whose tags or text a word of text mentions.
// It bounds the result so that a long history cannot crowd the prompt.
func SelectMemories(memories []shared.Memory, text string, max int) []shared.Memory {
	if max <= 0 {
		max = 20
	}
	pinned, relevant := splitMemories(memories)
	out := make([]shared.Memory, 0, max)
	out = append(out, pinned...)

	lowerText := strings.ToLower(text)
	scored := make([]scoredMemory, 0, len(relevant))
	for _, m := range relevant {
		score := 0
		for _, tag := range m.Tags {
			if tag != "" && strings.Contains(lowerText, strings.ToLower(tag)) {
				score += 2
			}
		}
		for _, word := range words(m.Text) {
			if len([]rune(word)) >= 2 && strings.Contains(lowerText, strings.ToLower(word)) {
				score++
			}
		}
		scored = append(scored, scoredMemory{memory: m, score: score})
	}
	// Newest first among equals, which keeps the assistant current.
	for i := 1; i < len(scored); i++ {
		for j := i; j > 0 && scored[j].score > scored[j-1].score; j-- {
			scored[j], scored[j-1] = scored[j-1], scored[j]
		}
	}
	for _, s := range scored {
		if len(out) >= max {
			break
		}
		if s.score > 0 {
			out = append(out, s.memory)
		}
	}
	// Fill the room left with the newest unpinned memories, so that the
	// assistant still knows what the user recently said.
	if len(out) < max {
		for i := len(scored) - 1; i >= 0 && len(out) < max; i-- {
			if scored[i].score == 0 {
				out = append(out, scored[i].memory)
			}
		}
	}
	if len(out) > max {
		out = out[:max]
	}
	return out
}

type scoredMemory struct {
	memory shared.Memory
	score  int
}

// words splits text on space and punctuation, which is enough to find the
// words of a Chinese sentence alongside the tags a memory carries.
func words(text string) []string {
	fields := strings.FieldsFunc(text, func(r rune) bool {
		switch r {
		case ' ', '\t', '\n', '，', '。', '、', '：', '；', ',', '.', ':', ';', '!', '?', '！', '？':
			return true
		}
		return false
	})
	if len(fields) > 40 {
		fields = fields[:40]
	}
	return fields
}
