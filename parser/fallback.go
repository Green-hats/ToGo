package parser

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"time"

	"togo/shared"
)

// Fallback parses text with rules, for when no model is configured or the
// upstream fails. It understands the ordinary ways people state a task in
// Chinese and English: a time ("明天下午三点", "tomorrow 10am"), a priority
// ("紧急", "!"), tags ("#工作") and lists ("@家里").
//
// The rules are deliberately conservative: they drop from the title only what
// they are sure they understood, so a failed rule costs a longer title rather
// than a wrong date.
type Fallback struct {
	// Now returns the current time, which lets tests fix the clock.
	Now func() time.Time
	// Location is the zone relative dates are resolved in.
	Location *time.Location
}

// NewFallback returns a parser for the zone, which uses the system clock.
func NewFallback(loc *time.Location) *Fallback {
	if loc == nil {
		loc = time.Local
	}
	return &Fallback{Now: time.Now, Location: loc}
}

// Name reports how the fallback parses, for the settings screen.
func (f *Fallback) Name() string { return "rule-based" }

// Analyze parses the text.
func (f *Fallback) Analyze(ctx context.Context, req shared.AnalyzeRequest) (shared.AnalyzeResult, error) {
	now := req.Now
	if now.IsZero() {
		now = f.Now()
	}
	loc := f.Location
	if req.TZ != "" {
		if l, err := time.LoadLocation(req.TZ); err == nil {
			loc = l
		}
	}
	now = now.In(loc)

	text := strings.TrimSpace(req.Text)
	if text == "" {
		return shared.AnalyzeResult{}, ErrNotConfigured
	}

	var draft shared.Draft
	draft.Raw = text
	draft.Source = req.Source
	if draft.Source == "" {
		draft.Source = "heuristic"
	}
	draft.Status = shared.StatusOpen
	draft.Confidence = 0.4

	rest := text

	// Tags and lists first: "#工作" and "@家里" are unambiguous, and removing
	// them keeps them out of the title.
	var tags []string
	for {
		loc := tagPattern.FindStringSubmatchIndex(rest)
		if loc == nil {
			break
		}
		tags = append(tags, rest[loc[2]:loc[3]])
		rest = strings.TrimSpace(rest[:loc[0]] + rest[loc[1]:])
	}
	for {
		loc := listPattern.FindStringSubmatchIndex(rest)
		if loc == nil {
			break
		}
		draft.List = rest[loc[2]:loc[3]]
		rest = strings.TrimSpace(rest[:loc[0]] + rest[loc[1]:])
	}
	draft.Tags = shared.NormalizeTags(tags)

	// Priority words.
	for _, word := range highPriorityWords {
		if strings.Contains(rest, word) {
			draft.Priority = shared.PriorityHigh
			rest = strings.ReplaceAll(rest, word, "")
		}
	}
	for _, word := range lowPriorityWords {
		if strings.Contains(rest, word) && draft.Priority == shared.PriorityNone {
			draft.Priority = shared.PriorityLow
			rest = strings.ReplaceAll(rest, word, "")
		}
	}
	rest = strings.TrimSpace(rest)

	// "每天" / "每周五" decide the repeat and leave a plain day word behind,
	// so the time parser still sees "周五" or "早上九点".
	repeat, rest := extractRepeat(rest)
	lead, rest := extractLead(rest)
	due, remind, rest := resolveTimes(rest, now, loc, lead)
	draft.DueAt = due
	draft.RemindAt = remind
	draft.RemindRepeat = repeat

	// "完成" as a status, for logging what was done.
	if strings.Contains(rest, "已完成") || strings.HasPrefix(strings.ToLower(rest), "done ") {
		draft.Status = shared.StatusDone
		rest = strings.ReplaceAll(rest, "已完成", "")
		rest = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(rest), "done"))
	}

	draft.Title = tidyTitle(rest)
	if draft.Title == "" {
		// "remind me at 9am" names a time and nothing else. Keep a title so
		// the draft can still be saved.
		if !draft.RemindAt.IsZero() || !draft.DueAt.IsZero() {
			if containsHan(text) {
				draft.Title = "提醒"
			} else {
				draft.Title = "Reminder"
			}
		} else {
			draft.Title = tidyTitle(text)
		}
	}
	if draft.Title == "" {
		return shared.AnalyzeResult{}, ErrNotConfigured
	}

	// A time the rules inferred is what the assistant is least sure about, so
	// it says which fields it filled.
	switch {
	case !draft.RemindAt.IsZero() && !draft.DueAt.IsZero() && !draft.RemindAt.Equal(draft.DueAt):
		draft.Confidence = 0.6
		draft.Rationale = "按输入里的时间设置了截止和提醒，请确认。"
	case !draft.RemindAt.IsZero():
		draft.Confidence = 0.6
		draft.Rationale = "按输入里的时间设置了提醒，请确认。"
		if draft.RemindRepeat != "" {
			draft.Rationale = "按输入里的时间设置了重复提醒，请确认。"
		}
	case !draft.DueAt.IsZero():
		draft.Confidence = 0.6
		draft.Rationale = "按输入里的时间词推断的日期，请确认。"
	default:
		draft.Rationale = "没有识别到时间，只有标题。"
	}

	result := shared.AnalyzeResult{
		Drafts: []shared.Draft{draft},
		Model:  "rule-based",
	}
	return result, nil
}

// The patterns and words the fallback understands.
var (
	// tagPattern matches "#工作" or "#work", in a rune-safe way.
	tagPattern = regexp.MustCompile(`#([\p{L}\p{N}_-]+)`)
	// listPattern matches "@家里" or "@work".
	listPattern = regexp.MustCompile(`@([\p{L}\p{N}_-]+)`)

	highPriorityWords = []string{"紧急", "重要", "很急", "马上", "尽快", "必须", "！", "!!", "urgent", "asap", "important"}
	lowPriorityWords  = []string{"有空", "不急", "以后", "someday", "low priority", "whenever"}
)

// chineseNumbers maps the digits people write in Chinese.
var chineseNumbers = map[string]int{
	"零": 0, "一": 1, "两": 2, "二": 2, "三": 3, "四": 4, "五": 5, "六": 6, "七": 7, "八": 8, "九": 9, "十": 10,
	"十一": 11, "十二": 12,
}

// dayOffsetWord is a day the user names relative to today.
type dayOffsetWord struct {
	word string
	// offset is how many days after today the word means.
	offset int
	// weekend asks for the coming Saturday.
	weekend bool
	// period is the time of day the word carries, as "明晚" does: it decides
	// whether "八点" means eight in the morning or at night.
	period string
	// hour is the time of day the word implies when no clock is stated.
	hour int
}

// parseWhen finds a date and time in text. It returns the time, the text with
// the words it understood removed, and whether it found anything.
func parseWhen(text string, now time.Time, loc *time.Location) (time.Time, string, bool) {
	rest := text
	base := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)

	dayOffset := 0
	foundDay := false
	weekdayRoll := false
	periodHint := ""
	hintHour := 0
	// "下周五" has to win over the shorter "下周", which is only "+7 days".
	// A bare "周五" may roll forward once the clock has passed; "本周五" and
	// "下周五" name a calendar week and do not.
	if delta, idx, n, roll, ok := chineseWeekday(rest, now); ok {
		dayOffset = delta
		foundDay = true
		weekdayRoll = roll
		rest = strings.TrimSpace(rest[:idx] + rest[idx+n:])
	}
	// An explicit date, "3月5日" or "next month 5th", wins over a relative day.
	for _, d := range dayOffsetWords {
		if foundDay {
			break
		}
		idx := strings.Index(strings.ToLower(rest), d.word)
		if idx < 0 {
			continue
		}
		dayOffset = d.offset
		periodHint = d.period
		hintHour = d.hour
		if d.weekend {
			// A weekend is the coming Saturday, or today when it is one.
			delta := (int(time.Saturday) - int(now.Weekday()) + 7) % 7
			dayOffset = delta
		}
		foundDay = true
		rest = strings.TrimSpace(rest[:idx] + rest[idx+len(d.word):])
		break
	}

	// English weekdays: "next friday" and "friday".
	lower := strings.ToLower(rest)
	for i, name := range weekdayNames {
		if foundDay {
			break
		}
		if idx := strings.Index(lower, name); idx >= 0 {
			target := time.Weekday(i)
			delta := (int(target) - int(now.Weekday()) + 7) % 7
			if delta == 0 {
				delta = 7
			}
			if strings.Contains(lower, "next "+name) {
				idx = strings.Index(lower, "next "+name)
				rest = strings.TrimSpace(rest[:idx] + rest[idx+len("next "+name):])
			} else {
				rest = strings.TrimSpace(rest[:idx] + rest[idx+len(name):])
			}
			dayOffset = delta
			foundDay = true
			break
		}
	}

	hour, minute, hasClock := parseClock(rest, periodHint)
	if hasClock {
		rest = removeClock(rest)
	} else if hintHour > 0 {
		// "明天早上" on its own means the morning: eight o'clock is a better
		// guess than the end of the day.
		hour, minute, hasClock = hintHour, 0, true
	}

	// A date written with digits: 3月5日, 5/6, 2026-03-05.
	if !foundDay {
		if t, ok := parseNumericDate(rest, now, loc); ok {
			if hasClock {
				t = time.Date(t.Year(), t.Month(), t.Day(), hour, minute, 0, 0, loc)
			}
			return t, strings.TrimSpace(removeNumericDate(rest)), true
		}
	}

	if !foundDay && !hasClock {
		return time.Time{}, text, false
	}

	due := base.AddDate(0, 0, dayOffset)
	if hasClock {
		due = time.Date(due.Year(), due.Month(), due.Day(), hour, minute, 0, 0, loc)
	} else {
		// A day without an hour is the end of that day: the user said when it
		// is due, not when they will start.
		due = time.Date(due.Year(), due.Month(), due.Day(), 23, 59, 0, 0, loc)
	}
	// "明天下午三点" said at four in the afternoon means tomorrow, but "三点"
	// said at four means five o'clock today.
	if !foundDay && hasClock && due.Before(now) {
		due = due.AddDate(0, 0, 1)
	}
	// "周五早上九点" said on Friday afternoon is next Friday, not earlier today.
	if weekdayRoll && !due.After(now) {
		due = due.AddDate(0, 0, 7)
	}
	return due, strings.TrimSpace(rest), true
}

// dayOffsetWords are the relative days people name. The order matters: the
// longer phrases come first, so that "大后天" is not read as "后天".
var dayOffsetWords = []dayOffsetWord{
	{word: "大后天", offset: 3},
	{word: "后天", offset: 2},
	{word: "明早", offset: 1, period: "早上", hour: 8},
	{word: "明晚", offset: 1, period: "晚上", hour: 20},
	{word: "明天", offset: 1},
	{word: "明儿", offset: 1},
	{word: "tomorrow", offset: 1},
	{word: "今晚", offset: 0, period: "晚上", hour: 20},
	{word: "今夜", offset: 0, period: "晚上", hour: 20},
	{word: "tonight", offset: 0, period: "晚上", hour: 20},
	{word: "今天", offset: 0},
	{word: "today", offset: 0},
	{word: "昨晚", offset: -1},
	{word: "昨天", offset: -1},
	{word: "yesterday", offset: -1},
	{word: "前天", offset: -2},
	{word: "下周", offset: 7},
	{word: "下星期", offset: 7},
	{word: "next week", offset: 7},
	{word: "周末", weekend: true},
	{word: "this weekend", weekend: true},
	{word: "下个月", offset: 30},
	{word: "next month", offset: 30},
}

// weekdayNames maps Go's weekdays to the English words that name them.
var weekdayNames = []string{"sunday", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday"}

// parseClock reads "下午三点", "15:30", "3pm", "上午十点一刻". hint is the
// time of day a word such as "明晚" carried, which the text itself may not say.
func parseClock(text, hint string) (hour, minute int, ok bool) {
	lower := strings.ToLower(text)

	// A period of the day shifts an hour written from 1 to 12.
	period := ""
	for _, p := range []string{"凌晨", "早上", "上午", "中午", "下午", "傍晚", "晚上", "夜里", "午夜"} {
		if strings.Contains(text, p) {
			period = p
			break
		}
	}
	if period == "" {
		period = hint
	}
	if period == "" {
		switch {
		case strings.Contains(lower, "am"):
			period = "am"
		case strings.Contains(lower, "pm"):
			period = "pm"
		}
	}

	// Digits with a colon: 15:30, 3:05.
	if m := clockColon.FindStringSubmatch(text); m != nil {
		h, err1 := strconv.Atoi(m[1])
		mi := 0
		var err2 error
		if m[2] != "" {
			mi, err2 = strconv.Atoi(m[2])
		}
		if err1 == nil && err2 == nil && h <= 24 && mi < 60 {
			return applyPeriod(h, mi, period), mi, true
		}
	}

	// Digits with a unit: 15点, 3点30, 15时.
	if m := clockUnit.FindStringSubmatch(text); m != nil {
		h, err1 := strconv.Atoi(m[1])
		mi := 0
		var err2 error
		if m[2] != "" {
			mi, err2 = strconv.Atoi(m[2])
		}
		if err1 == nil && err2 == nil && h <= 24 && mi < 60 {
			return applyPeriod(h, mi, period), mi, true
		}
	}

	// Chinese digits: 下午三点.
	if m := clockChinese.FindStringSubmatch(text); m != nil {
		if h, good := chineseNumbers[m[1]]; good {
			mi := parseChineseMinutes(m[2])
			return applyPeriod(h, mi, period), mi, true
		}
	}

	// English "3pm", "at 3".
	if m := clockEnglish.FindStringSubmatch(lower); m != nil {
		h, err := strconv.Atoi(m[1])
		mi := 0
		if m[2] != "" {
			mi, _ = strconv.Atoi(m[2])
		}
		if err == nil && h <= 24 && mi < 60 {
			if strings.Contains(lower, "pm") && h < 12 {
				h += 12
			}
			if strings.Contains(lower, "am") && h == 12 {
				h = 0
			}
			return h, mi, true
		}
	}
	return 0, 0, false
}

var (
	clockColon   = regexp.MustCompile(`(\d{1,2})[:：](\d{2})`)
	clockUnit    = regexp.MustCompile(`(\d{1,2})\s*[点时](\d{1,2})?分?`)
	clockChinese = regexp.MustCompile(`([零一两二三四五六七八九十]{1,2})点(半|一刻|三刻|[零一两二三四五六七八九十]{1,3}分?)?`)
	clockEnglish = regexp.MustCompile(`\b(?:at\s+)?(\d{1,2})(?::(\d{2}))?\s*(am|pm)\b`)
)

// applyPeriod turns an hour of the afternoon into the 24-hour clock.
func applyPeriod(hour, minute int, period string) int {
	switch period {
	case "下午", "傍晚", "晚上", "夜里", "pm":
		if hour < 12 {
			return hour + 12
		}
	case "中午":
		if hour < 11 {
			return hour + 12
		}
	case "午夜":
		if hour == 12 {
			return 0
		}
	}
	return hour
}

// parseChineseMinutes reads the minutes of "十点一刻".
func parseChineseMinutes(word string) int {
	switch word {
	case "", "整":
		return 0
	case "半":
		return 30
	case "一刻":
		return 15
	case "三刻":
		return 45
	}
	word = strings.TrimSuffix(word, "分")
	if word == "" {
		return 0
	}
	if n, ok := chineseNumbers[word]; ok {
		return n
	}
	return 0
}

// removeClock takes the words parseClock understood out of text.
func removeClock(text string) string {
	for _, re := range []*regexp.Regexp{clockColon, clockUnit, clockChinese, clockEnglish} {
		text = re.ReplaceAllString(text, " ")
	}
	for _, word := range []string{"凌晨", "早上", "上午", "中午", "下午", "傍晚", "晚上", "夜里", "午夜", "今晚", "明早", "明晚", "am", "pm", "at "} {
		text = strings.ReplaceAll(text, word, " ")
	}
	return tidyTitle(text)
}

// remindWords are the phrases that attach a time to a reminder. Longer ones
// come first so "提醒我" is not read as the shorter "提醒".
var remindWords = []string{"提醒我", "remind me to", "remind me", "提醒"}

// extractRepeat pulls "每天" / "每周五" / "daily" out of text. A weekly
// weekday is rewritten as the weekday word ("每周五" → "周五") so parseWhen
// still sees it.
func extractRepeat(text string) (repeat, rest string) {
	rest = text
	if m := everyWeekday.FindStringSubmatchIndex(rest); m != nil {
		day := rest[m[2]:m[3]]
		rest = strings.TrimSpace(rest[:m[0]] + "周" + day + rest[m[1]:])
		return shared.RepeatWeekly, rest
	}
	replacers := []struct {
		old    string
		repeat string
	}{
		{"every week", shared.RepeatWeekly},
		{"every day", shared.RepeatDaily},
		{"每周", shared.RepeatWeekly},
		{"每星期", shared.RepeatWeekly},
		{"每天", shared.RepeatDaily},
		{"每日", shared.RepeatDaily},
		{"weekly", shared.RepeatWeekly},
		{"daily", shared.RepeatDaily},
	}
	lower := strings.ToLower(rest)
	for _, r := range replacers {
		idx := strings.Index(lower, r.old)
		if idx < 0 {
			continue
		}
		rest = strings.TrimSpace(rest[:idx] + rest[idx+len(r.old):])
		return r.repeat, rest
	}
	return "", rest
}

var everyWeekday = regexp.MustCompile(`每(?:周|星期|礼拜)([一二三四五六日天])`)

// extractLead reads "提前半小时" / "30 minutes before" and removes it.
func extractLead(text string) (time.Duration, string) {
	type lead struct {
		re   *regexp.Regexp
		unit time.Duration
		half bool
		bare time.Duration
	}
	leads := []lead{
		{re: regexp.MustCompile(`提前\s*半\s*个?\s*小时`), bare: 30 * time.Minute},
		{re: regexp.MustCompile(`提前\s*一刻钟?`), bare: 15 * time.Minute},
		{re: regexp.MustCompile(`提前\s*(\d+)\s*分钟`), unit: time.Minute},
		{re: regexp.MustCompile(`提前\s*(\d+)\s*个?\s*小时`), unit: time.Hour},
		{re: regexp.MustCompile(`提前\s*(\d+)\s*天`), unit: 24 * time.Hour},
		{re: regexp.MustCompile(`(?i)half an hour before`), bare: 30 * time.Minute},
		{re: regexp.MustCompile(`(?i)an hour before`), bare: time.Hour},
		{re: regexp.MustCompile(`(?i)(\d+)\s*minutes?\s*before`), unit: time.Minute},
		{re: regexp.MustCompile(`(?i)(\d+)\s*hours?\s*before`), unit: time.Hour},
	}
	for _, l := range leads {
		m := l.re.FindStringSubmatchIndex(text)
		if m == nil {
			continue
		}
		d := l.bare
		if l.unit > 0 && len(m) >= 4 {
			n, err := strconv.Atoi(text[m[2]:m[3]])
			if err != nil || n <= 0 {
				continue
			}
			d = time.Duration(n) * l.unit
		}
		if d <= 0 {
			continue
		}
		rest := strings.TrimSpace(text[:m[0]] + text[m[1]:])
		return d, rest
	}
	return 0, text
}

// resolveTimes decides due and remind. A lead ("提前半小时") makes the stated
// time the due time and the reminder earlier by that much. A reminder phrase
// attaches the neighbouring time to the reminder; a second time, if there is
// one, stays the due time. With only one time, both fields use it: the user
// is told to do the task then.
func resolveTimes(text string, now time.Time, loc *time.Location, lead time.Duration) (due, remind time.Time, rest string) {
	if lead > 0 {
		cleaned := stripRemindWords(text)
		if t, remainder, ok := parseWhen(cleaned, now, loc); ok {
			return t, t.Add(-lead), strings.TrimSpace(stripRemindWords(remainder))
		}
		return time.Time{}, time.Time{}, strings.TrimSpace(cleaned)
	}
	idx, word := findRemind(text)
	if idx < 0 {
		if t, remainder, ok := parseWhen(text, now, loc); ok {
			return t, time.Time{}, remainder
		}
		return time.Time{}, time.Time{}, text
	}
	before, after := text[:idx], text[idx+len(word):]
	beforeClause := lastClause(before)
	afterClause := firstClause(after)
	bt, bok := remindTime(beforeClause, now, loc)
	at, aok := remindTime(afterClause, now, loc)
	switch {
	case bok && aok:
		remind = bt
		due = at
	case bok:
		remind = bt
		earlier := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(before), strings.TrimSpace(beforeClause)))
		if t, _, ok := parseWhen(earlier, now, loc); ok && !sameMinute(t, bt) {
			due = t
		} else {
			due = bt
		}
	case aok:
		remind = at
		due = at
	default:
		if t, ok := remindTime(before+" "+after, now, loc); ok {
			remind = t
			due = t
		}
	}
	rest = stripRemindWords(text)
	rest = removeUnderstoodTime(rest, now, loc)
	return due, remind, strings.TrimSpace(rest)
}

// remindTime parses a time that belongs to a reminder. A day with no clock
// ("周五提醒我") is 09:00, which is when a nudge is useful; a due date with
// no clock stays the end of the day.
func remindTime(text string, now time.Time, loc *time.Location) (time.Time, bool) {
	t, _, ok := parseWhen(text, now, loc)
	if !ok {
		return time.Time{}, false
	}
	if _, _, clock := parseClock(text, ""); !clock {
		lt := t.In(loc)
		if lt.Hour() == 23 && lt.Minute() == 59 {
			// A reminder with a day and no clock is the morning of that day.
			// A due date with no clock stays 23:59; this only applies to the
			// reminder side.
			t = time.Date(lt.Year(), lt.Month(), lt.Day(), 9, 0, 0, 0, loc)
		}
	}
	// "周五早上九点" said on Friday afternoon: parseWhen kept Friday because
	// 23:59 was still ahead, then the morning clock landed in the past.
	// "下周五" and "本周五" already name a week, so they are not rolled.
	if _, _, _, roll, ok := chineseWeekday(text, now); ok && roll && !t.After(now) {
		t = t.AddDate(0, 0, 7)
	}
	return t, true
}

func findRemind(text string) (int, string) {
	lower := strings.ToLower(text)
	for _, word := range remindWords {
		idx := strings.Index(lower, word)
		if idx >= 0 {
			return idx, text[idx : idx+len(word)]
		}
	}
	return -1, ""
}

func stripRemindWords(text string) string {
	lower := strings.ToLower(text)
	for _, word := range remindWords {
		for {
			idx := strings.Index(lower, word)
			if idx < 0 {
				break
			}
			text = text[:idx] + text[idx+len(word):]
			lower = strings.ToLower(text)
		}
	}
	return strings.TrimSpace(text)
}

func removeUnderstoodTime(text string, now time.Time, loc *time.Location) string {
	rest := text
	for i := 0; i < 4; i++ {
		_, remainder, ok := parseWhen(rest, now, loc)
		if !ok || remainder == rest {
			break
		}
		rest = remainder
	}
	return strings.TrimSpace(rest)
}

func lastClause(s string) string {
	s = strings.TrimSpace(s)
	cut := 0
	for _, sep := range []string{"，", "。", "；", ",", ";", "\n"} {
		if i := strings.LastIndex(s, sep); i >= 0 && i+len(sep) > cut {
			cut = i + len(sep)
		}
	}
	return strings.TrimSpace(s[cut:])
}

func firstClause(s string) string {
	s = strings.TrimSpace(s)
	end := len(s)
	for _, sep := range []string{"，", "。", "；", ",", ";", "\n"} {
		if i := strings.Index(s, sep); i >= 0 && i < end {
			end = i
		}
	}
	return strings.TrimSpace(s[:end])
}

func sameMinute(a, b time.Time) bool {
	return a.Truncate(time.Minute).Equal(b.Truncate(time.Minute))
}

func containsHan(s string) bool {
	for _, r := range s {
		if r >= 0x4E00 && r <= 0x9FFF {
			return true
		}
	}
	return false
}

// chineseWeekdayPattern matches "周五", "星期一", "下周五", "本礼拜三",
// "下个星期天". The optional prefix selects the week. Longer prefixes are
// listed first so "下个" wins over "下" and "这个" wins over "这".
var chineseWeekdayPattern = regexp.MustCompile(`(下下|下个|下|本|这个|这)?(星期|礼拜|周)([一二三四五六日天])`)

// chineseWeekday reads a Chinese weekday. delta is the number of days from
// today, and may be negative for "本周" when that day has already passed.
// roll is true only for a bare weekday ("周五"), which means the next
// occurrence and moves forward once the clock has passed. "下周五" is the
// Friday of next week (Monday–Sunday), not "the next Friday, plus seven days".
func chineseWeekday(text string, now time.Time) (delta, idx, n int, roll bool, ok bool) {
	matches := chineseWeekdayPattern.FindAllStringSubmatchIndex(text, -1)
	if len(matches) == 0 {
		return 0, 0, 0, false, false
	}
	best := matches[0]
	for _, m := range matches[1:] {
		if m[0] < best[0] || (m[0] == best[0] && m[1]-m[0] > best[1]-best[0]) {
			best = m
		}
	}
	day, dayOK := weekdayFromHan(text[best[6]:best[7]])
	if !dayOK {
		return 0, 0, 0, false, false
	}
	prefix := ""
	if best[2] >= 0 {
		prefix = text[best[2]:best[3]]
	}
	today := mondayIndex(now.Weekday())
	want := mondayIndex(day)
	switch prefix {
	case "本", "这", "这个":
		delta = want - today
	case "下", "下个":
		delta = (7 - today) + want
	case "下下":
		delta = (7 - today) + want + 7
	default:
		delta = (int(day) - int(now.Weekday()) + 7) % 7
		roll = true
	}
	return delta, best[0], best[1] - best[0], roll, true
}

// mondayIndex numbers Monday as 0 and Sunday as 6, which is the week
// "本周" and "下周" use.
func mondayIndex(day time.Weekday) int {
	if day == time.Sunday {
		return 6
	}
	return int(day) - int(time.Monday)
}

func weekdayFromHan(s string) (time.Weekday, bool) {
	switch s {
	case "一":
		return time.Monday, true
	case "二":
		return time.Tuesday, true
	case "三":
		return time.Wednesday, true
	case "四":
		return time.Thursday, true
	case "五":
		return time.Friday, true
	case "六":
		return time.Saturday, true
	case "日", "天":
		return time.Sunday, true
	default:
		return 0, false
	}
}

// StripScheduleWords removes weekday phrases the parser understood, so a
// title the model copied from the sentence does not keep "下周五" or a
// leftover "五". It is used when a due time or a reminder was actually set.
func StripScheduleWords(title string) string {
	cleaned := chineseWeekdayPattern.ReplaceAllString(title, " ")
	for _, word := range []string{"下下星期", "下下礼拜", "下下周", "下个星期", "下个礼拜", "下个周", "下星期", "下礼拜", "下周", "这个星期", "这个礼拜", "这个周", "这星期", "这礼拜", "这周", "本星期", "本礼拜", "本周"} {
		cleaned = strings.ReplaceAll(cleaned, word, " ")
	}
	return tidyTitle(cleaned)
}

// numericDate matches a date written with digits.
var numericDate = regexp.MustCompile(`(\d{4})[-/年](\d{1,2})[-/月](\d{1,2})日?`)
var monthDayDate = regexp.MustCompile(`(\d{1,2})[/月](\d{1,2})日?`)

// parseNumericDate reads "3月5日", "5/6", "2026-03-05".
func parseNumericDate(text string, now time.Time, loc *time.Location) (time.Time, bool) {
	if m := numericDate.FindStringSubmatch(text); m != nil {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		if mo >= 1 && mo <= 12 && d >= 1 && d <= 31 {
			return time.Date(y, time.Month(mo), d, 0, 0, 0, 0, loc), true
		}
	}
	if m := monthDayDate.FindStringSubmatch(text); m != nil {
		mo, _ := strconv.Atoi(m[1])
		d, _ := strconv.Atoi(m[2])
		if mo >= 1 && mo <= 12 && d >= 1 && d <= 31 {
			t := time.Date(now.Year(), time.Month(mo), d, 0, 0, 0, 0, loc)
			if t.Before(time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)) {
				t = t.AddDate(1, 0, 0)
			}
			return t, true
		}
	}
	return time.Time{}, false
}

// removeNumericDate takes the date out of text.
func removeNumericDate(text string) string {
	text = numericDate.ReplaceAllString(text, " ")
	text = monthDayDate.ReplaceAllString(text, " ")
	return text
}

// tidyTitle squeezes space and drops the words that only introduce a task:
// "帮我"、"记得"、"我要" and a trailing "吧".
func tidyTitle(text string) string {
	text = strings.ReplaceAll(text, "\u3000", " ")
	fields := strings.Fields(text)
	text = strings.Join(fields, " ")
	for _, prefix := range []string{"帮我", "请帮我", "记得", "提醒我", "我要", "我需要", "要", "please ", "remind me to ", "i need to ", "todo: ", "task: "} {
		text = strings.TrimPrefix(text, prefix)
	}
	for _, prefix := range []string{"to ", "at "} {
		text = strings.TrimPrefix(text, prefix)
	}
	text = strings.TrimSpace(text)
	text = strings.TrimRight(text, "吧。，,. ")
	// A title that is punctuation alone carries nothing.
	trimmed := strings.TrimSpace(strings.Trim(text, "。，,.!！?？ "))
	if trimmed == "" {
		return ""
	}
	return text
}
