// Package ai turns the user's words into tasks, through an OpenAI-compatible
// chat-completions endpoint.
//
// DeepSeek is the default upstream, but any compatible service works: the base
// URL, the model and the key are settings, so the app can follow a provider's
// change or point at a model running beside the server. When no endpoint is
// configured, the package falls back to a small rule-based parser that still
// understands "明天下午三点 交周报 #工作".
package parser

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"togo/shared"
)

// Config points the analyzer at an OpenAI-compatible chat endpoint.
type Config struct {
	// BaseURL is the root of the API, such as "https://api.deepseek.com".
	// "/chat/completions" is appended to it.
	BaseURL string
	// APIKey authenticates the request.
	APIKey string
	// Model is the model to call, such as "deepseek-chat".
	Model string
	// Timeout bounds one call. Zero is 45 seconds.
	Timeout time.Duration
	// Temperature, 0 to 2. Zero is 0.2, which keeps the JSON steady.
	Temperature float64
	// MaxTokens caps the answer. Zero is 1200.
	MaxTokens int
}

// Enabled reports whether the config names an endpoint.
func (c Config) Enabled() bool { return strings.TrimSpace(c.BaseURL) != "" }

// ErrNotConfigured is returned when Analyze has no endpoint to call.
var ErrNotConfigured = errors.New("parser: no endpoint configured")

// Analyzer turns text into drafts.
type Analyzer interface {
	// Analyze parses the request's text into drafts and memories.
	Analyze(ctx context.Context, req shared.AnalyzeRequest) (shared.AnalyzeResult, error)
	// Name says which model answers, for the health check and the settings.
	Name() string
}

// Client calls an OpenAI-compatible endpoint.
type Client struct {
	cfg Config
	hc  *http.Client
}

// New returns a client for the config. The caller uses Fallback when Enabled
// is false.
func New(cfg Config) *Client {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 45 * time.Second
	}
	if cfg.Temperature == 0 {
		cfg.Temperature = 0.2
	}
	if cfg.MaxTokens == 0 {
		cfg.MaxTokens = 1200
	}
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	return &Client{cfg: cfg, hc: &http.Client{Timeout: cfg.Timeout}}
}

// Name reports the model the client calls.
func (c *Client) Name() string { return c.cfg.Model }

// Analyze sends the prompt and parses the JSON answer.
func (c *Client) Analyze(ctx context.Context, req shared.AnalyzeRequest) (shared.AnalyzeResult, error) {
	if !c.cfg.Enabled() {
		return shared.AnalyzeResult{}, ErrNotConfigured
	}
	body := chatRequest{
		Model:       c.cfg.Model,
		Temperature: c.cfg.Temperature,
		MaxTokens:   c.cfg.MaxTokens,
		Messages: []chatMessage{
			{Role: "system", Content: SystemPrompt(req)},
			{Role: "user", Content: UserPrompt(req)},
		},
		ResponseFormat: &responseFormat{Type: "json_object"},
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return shared.AnalyzeResult{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.BaseURL+"/chat/completions", bytes.NewReader(raw))
	if err != nil {
		return shared.AnalyzeResult{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if c.cfg.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	}
	res, err := c.hc.Do(httpReq)
	if err != nil {
		return shared.AnalyzeResult{}, err
	}
	defer res.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return shared.AnalyzeResult{}, err
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return shared.AnalyzeResult{}, fmt.Errorf("parser: upstream %s: %s", res.Status, truncate(string(payload), 400))
	}
	var answer chatResponse
	if err := json.Unmarshal(payload, &answer); err != nil {
		return shared.AnalyzeResult{}, fmt.Errorf("parser: decode answer: %w", err)
	}
	if len(answer.Choices) == 0 {
		return shared.AnalyzeResult{}, errors.New("parser: the model answered nothing")
	}
	content := answer.Choices[0].Message.Content
	result, err := ParseResult(content, req)
	if err != nil {
		return shared.AnalyzeResult{}, err
	}
	if answer.Model != "" {
		result.Model = answer.Model
	} else {
		result.Model = c.cfg.Model
	}
	return result, nil
}

type chatRequest struct {
	Model          string          `json:"model"`
	Messages       []chatMessage   `json:"messages"`
	Temperature    float64         `json:"temperature"`
	MaxTokens      int             `json:"max_tokens,omitempty"`
	ResponseFormat *responseFormat `json:"response_format,omitempty"`
}

type responseFormat struct {
	Type string `json:"type"`
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatResponse struct {
	Model   string `json:"model"`
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
}

// modelAnswer is the shape the system prompt asks the model for.
type modelAnswer struct {
	Drafts   []shared.Draft           `json:"drafts"`
	Memories []shared.MemoryCandidate `json:"memories"`
	Reply    string                   `json:"reply"`
}

// ParseResult reads the model's answer, which may be bare JSON or JSON in a
// fenced code block, and normalizes what it holds.
func ParseResult(content string, req shared.AnalyzeRequest) (shared.AnalyzeResult, error) {
	jsonText := extractJSON(content)
	if jsonText == "" {
		return shared.AnalyzeResult{}, fmt.Errorf("parser: the model answered no JSON: %s", truncate(content, 300))
	}
	var answer modelAnswer
	if err := json.Unmarshal([]byte(jsonText), &answer); err != nil {
		return shared.AnalyzeResult{}, fmt.Errorf("parser: decode the model's JSON: %w", err)
	}
	result := shared.AnalyzeResult{Drafts: answer.Drafts, Memories: answer.Memories, Reply: strings.TrimSpace(answer.Reply)}
	now := req.Now
	if now.IsZero() {
		now = time.Now()
	}
	kept := result.Drafts[:0]
	for i := range result.Drafts {
		d := &result.Drafts[i]
		d.Normalize()
		if d.Title == "" {
			continue // a draft without a title carries nothing
		}
		if !d.DueAt.IsZero() || !d.RemindAt.IsZero() {
			// The model sometimes copies "下周五" into the title, or only
			// strips "下周" and leaves "五". The same phrases the rules
			// understand are not part of the task.
			if cleaned := StripScheduleWords(d.Title); cleaned != "" {
				d.Title = cleaned
			}
		}
		if d.DueAt.IsZero() == false && d.DueAt.Before(now.Add(-365*24*time.Hour)) {
			// A date the model misread, such as 1970: drop it rather than
			// storing what the user never meant.
			d.DueAt = time.Time{}
		}
		if d.Raw == "" {
			d.Raw = req.Text
		}
		if d.Source == "" {
			d.Source = "ai"
		}
		kept = append(kept, *d)
	}
	result.Drafts = kept
	if len(result.Drafts) == 0 {
		return shared.AnalyzeResult{}, errors.New("parser: the model found no task in the words")
	}
	return result, nil
}

// extractJSON takes the JSON object out of an answer that may wrap it in a
// code fence or in prose.
func extractJSON(s string) string {
	s = strings.TrimSpace(s)
	if start := strings.Index(s, "```"); start >= 0 {
		rest := s[start+3:]
		if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
			rest = rest[nl+1:]
		}
		if end := strings.Index(rest, "```"); end >= 0 {
			rest = rest[:end]
		}
		if trimmed := strings.TrimSpace(rest); strings.HasPrefix(trimmed, "{") {
			s = trimmed
		}
	}
	start := strings.IndexByte(s, '{')
	end := strings.LastIndexByte(s, '}')
	if start < 0 || end <= start {
		return ""
	}
	return s[start : end+1]
}

// truncate shortens s to n bytes for an error message.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
