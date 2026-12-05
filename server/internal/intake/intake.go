// Package intake turns a Telegram message into tasks, using the same parser
// the HTTP API uses: the configured model, then the rule parser when the
// model is absent, over quota, or fails. Memories are folded into the prompt
// and not written back; the user did not confirm them.
package intake

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"togo/parser"
	"togo/server/internal/asr"
	"togo/server/store"
	"togo/shared"
)

// Analyzer is the model, or the rule parser standing in for one.
type Analyzer interface {
	Analyze(ctx context.Context, req shared.AnalyzeRequest) (shared.AnalyzeResult, error)
	Name() string
}

// Transcriber is the speech recognizer.
type Transcriber interface {
	Transcribe(ctx context.Context, wav []byte, language string) (asr.Result, error)
	Name() string
}

// NamedTranscriber accepts a filename, which is how an Ogg voice note is
// distinguished from a WAV.
type NamedTranscriber interface {
	TranscribeNamed(ctx context.Context, filename string, audio []byte, language string) (asr.Result, error)
}

// Service creates tasks for one user.
type Service struct {
	Store         *store.Store
	AI            Analyzer
	ASR           Transcriber
	MaxAnalyze    int
	MaxTranscribe int
	Now           func() time.Time
}

// Result is what a message became.
type Result struct {
	Tasks []shared.Task
	// Note is a short remark when the rules stood in for the model.
	Note string
}

// ErrNoTask means the words did not describe a task.
var ErrNoTask = errors.New("intake: no task")

// ErrNoSpeech means voice is not configured, or the recording was empty.
var ErrNoSpeech = errors.New("intake: speech is not configured")

// ErrQuota means the daily speech cap is spent. Text falls back to the rules
// instead of returning this.
var ErrQuota = errors.New("intake: quota")

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) analyzeCap() int {
	if s.MaxAnalyze <= 0 {
		return 200
	}
	return s.MaxAnalyze
}

func (s *Service) transcribeCap() int {
	if s.MaxTranscribe <= 0 {
		return 200
	}
	return s.MaxTranscribe
}

// Transcribe runs audio through the configured recognizer and counts it
// against the same daily cap as the HTTP endpoint.
func (s *Service) Transcribe(ctx context.Context, userID, filename string, audio []byte) (string, error) {
	if s.ASR == nil {
		return "", ErrNoSpeech
	}
	now := s.now()
	n, err := s.Store.BumpUsage(ctx, userID, now.Format("2006-01-02"), "transcribe")
	if err != nil {
		return "", err
	}
	if n > s.transcribeCap() {
		return "", ErrQuota
	}
	var result asr.Result
	if named, ok := s.ASR.(NamedTranscriber); ok {
		result, err = named.TranscribeNamed(ctx, filename, audio, "zh")
	} else {
		result, err = s.ASR.Transcribe(ctx, audio, "zh")
	}
	if err != nil {
		return "", err
	}
	return result.Text, nil
}

// Save parses text and stores the drafts as tasks. The ids and updated_at are
// the server's, so a later pull delivers them under last-writer-wins.
func (s *Service) Save(ctx context.Context, userID, text, tz string) (Result, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Result{}, ErrNoTask
	}
	now := s.now()
	parsed, note, err := s.parse(ctx, userID, text, tz, now)
	if err != nil {
		return Result{}, err
	}
	if len(parsed.Drafts) == 0 {
		return Result{}, ErrNoTask
	}
	out := Result{Note: note}
	for _, draft := range parsed.Drafts {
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
			Source:       shared.SourceTelegram,
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		if task.Status == "" {
			task.Status = shared.StatusOpen
		}
		if task.Status == shared.StatusDone {
			task.DoneAt = now
		}
		stored, err := s.Store.WriteTask(ctx, userID, task, nil)
		if err != nil {
			return out, err
		}
		out.Tasks = append(out.Tasks, stored)
	}
	if len(out.Tasks) == 0 {
		return Result{}, ErrNoTask
	}
	return out, nil
}

func (s *Service) parse(ctx context.Context, userID, text, tz string, now time.Time) (shared.AnalyzeResult, string, error) {
	req := shared.AnalyzeRequest{
		Text:   text,
		Now:    now,
		TZ:     tz,
		Locale: "zh-Hans",
		Source: "telegram",
	}
	if mems, err := s.Store.MemoriesSince(ctx, userID, time.Time{}, 200); err == nil {
		req.Memories = parser.SelectMemories(mems, text, 20)
	}
	rules := parser.NewFallback(location(tz))
	model := s.AI != nil && s.AI.Name() != "" && s.AI.Name() != "rule-based"
	if !model {
		result, err := rules.Analyze(ctx, req)
		return result, "", err
	}
	n, err := s.Store.BumpUsage(ctx, userID, now.Format("2006-01-02"), "analyze")
	if err != nil {
		return shared.AnalyzeResult{}, "", err
	}
	if n > s.analyzeCap() {
		result, err := rules.Analyze(ctx, req)
		return result, "今天的 AI 次数用完了，这是规则解析。", err
	}
	result, err := s.AI.Analyze(ctx, req)
	if err != nil {
		result, ferr := rules.Analyze(ctx, req)
		if ferr != nil {
			return shared.AnalyzeResult{}, "", err
		}
		return result, "云端 AI 暂时不可用，这是规则解析。", nil
	}
	return result, "", nil
}

func location(tz string) *time.Location {
	if tz == "" {
		return time.UTC
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return time.UTC
	}
	return loc
}

func newID() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(raw[:])
}
