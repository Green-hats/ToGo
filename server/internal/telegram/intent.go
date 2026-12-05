package telegram

import (
	"regexp"
	"strings"
)

// kind is what a linked chat's text is asking for. Anything that is not a
// short command becomes a new task, which is the common case.
type kind int

const (
	kindCreate kind = iota
	kindToday
	kindOpen
	kindDone
	kindDelete
	kindHelp
	kindCancel
)

func classify(text string) (kind, string) {
	raw := strings.TrimSpace(text)
	low := strings.ToLower(raw)
	switch {
	case low == "/help" || low == "help" || raw == "帮助" || strings.HasPrefix(low, "/help "):
		return kindHelp, ""
	case low == "/cancel" || raw == "取消":
		return kindCancel, ""
	case strings.HasPrefix(low, "/today"):
		return kindToday, ""
	case strings.HasPrefix(low, "/list") || strings.HasPrefix(low, "/tasks"):
		return kindOpen, ""
	case strings.HasPrefix(low, "/done"):
		return kindDone, strings.TrimSpace(raw[len("/done"):])
	case strings.HasPrefix(low, "/delete"):
		return kindDelete, strings.TrimSpace(raw[len("/delete"):])
	case strings.HasPrefix(low, "/del"):
		return kindDelete, strings.TrimSpace(raw[len("/del"):])
	}
	// A sentence that names a reminder or a clock is a task, even when it
	// also contains "完成" ("提醒我完成作业").
	if looksLikeTask(raw) {
		return kindCreate, ""
	}
	norm := strings.TrimRight(strings.ToLower(raw), "？?。！! ")
	if isPhrase(norm, todayPhrases) {
		return kindToday, ""
	}
	if isPhrase(norm, openPhrases) {
		return kindOpen, ""
	}
	if q, ok := firstMatch(donePatterns, raw); ok {
		return kindDone, q
	}
	if q, ok := firstMatch(deletePatterns, raw); ok {
		return kindDelete, q
	}
	return kindCreate, ""
}

func looksLikeTask(text string) bool {
	low := strings.ToLower(text)
	for _, word := range []string{"提醒我", "remind me", "提前"} {
		if strings.Contains(low, word) {
			return true
		}
	}
	// A clock, or a day word together with something longer than a command.
	if clockish.MatchString(text) {
		return true
	}
	return false
}

var clockish = regexp.MustCompile(`\d{1,2}\s*[:：点时]|\d{1,2}\s*(am|pm)\b|(早上|上午|下午|晚上|中午)\s*\d`)

var todayPhrases = []string{
	"今天有什么", "今天有哪些", "今天要做什么", "今天的任务", "今天有啥", "今天要干啥",
	"what's today", "whats today", "what do i have today", "today",
}

var openPhrases = []string{
	"有什么任务", "有哪些任务", "未完成", "未完成的任务", "待办", "我的任务", "任务列表",
	"list", "tasks", "my tasks",
}

var donePatterns = []*regexp.Regexp{
	regexp.MustCompile(`^(.+?)(?:那个|那件)?(?:做完了|完成了|搞定了|标为完成了?)$`),
	regexp.MustCompile(`^(?:请)?(?:帮我)?(?:把)?(?:完成了?|搞定了?|做完了?)[:：\s]+(.+)$`),
	regexp.MustCompile(`(?i)^(?:done|complete|finish)[:\s]+(.+)$`),
	regexp.MustCompile(`(?i)^(.+?)\s+is\s+done$`),
}

var deletePatterns = []*regexp.Regexp{
	regexp.MustCompile(`^(?:请)?(?:帮我)?(?:把)?(?:删除|删掉|去掉)[:：\s]*(.+?)(?:吧)?$`),
	regexp.MustCompile(`(?i)^(?:delete|remove)[:\s]+(.+)$`),
}

func isPhrase(text string, phrases []string) bool {
	for _, phrase := range phrases {
		if text == phrase {
			return true
		}
	}
	return false
}

func firstMatch(patterns []*regexp.Regexp, text string) (string, bool) {
	text = strings.TrimSpace(text)
	for _, re := range patterns {
		m := re.FindStringSubmatch(text)
		if m == nil {
			continue
		}
		q := strings.TrimSpace(m[len(m)-1])
		q = strings.Trim(q, "。！!？?吧 ")
		if q == "" || q == "那个" || q == "那件" {
			return "", true
		}
		return q, true
	}
	return "", false
}
