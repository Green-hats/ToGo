// Package asr transcribes recorded speech, through DeepSeek's speech-to-text
// API by default and through any OpenAI-compatible /audio/transcriptions
// endpoint when configured.
//
// Both are sent the whole recording in one request: the app records while the
// button is held (or toggled), stops at 120 seconds, and uploads 16 kHz mono
// PCM WAV, the format DeepSeek's API takes and every other endpoint accepts.
package asr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"time"
)

// Config points the transcriber at an endpoint.
type Config struct {
	// BaseURL is the root of the API, such as "https://api.deepseek.com".
	BaseURL string
	// APIKey authenticates the request.
	APIKey string
	// Model is the transcription model for an OpenAI-compatible endpoint,
	// such as "whisper-1". DeepSeek's ASR takes none.
	Model string
	// Protocol is "deepseek" or "openai", which decides the path and the
	// multipart fields. An empty value is "deepseek".
	Protocol string
	// Timeout bounds one request, upload included. Zero is 90 seconds.
	Timeout time.Duration
}

// Enabled reports whether the config names an endpoint.
func (c Config) Enabled() bool { return strings.TrimSpace(c.BaseURL) != "" }

// ErrNotConfigured is returned when no endpoint is configured.
var ErrNotConfigured = errors.New("asr: no endpoint configured")

// Transcriber turns a WAV recording into text.
type Transcriber interface {
	// Transcribe sends the WAV bytes and returns the transcript.
	Transcribe(ctx context.Context, wav []byte, language string) (Result, error)
	// Name says which service answers, for the health check.
	Name() string
}

// Result is a transcript.
type Result struct {
	// Text is what was said.
	Text string `json:"text"`
	// DurationMs is how long the audio runs, when the service says so.
	DurationMs int `json:"durationMs,omitempty"`
	// Service names the endpoint that answered.
	Service string `json:"service,omitempty"`
}

// Client calls the endpoint.
type Client struct {
	cfg Config
	hc  *http.Client
}

// New returns a client for the config.
func New(cfg Config) *Client {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 90 * time.Second
	}
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if cfg.Protocol == "" {
		cfg.Protocol = "deepseek"
	}
	return &Client{cfg: cfg, hc: &http.Client{Timeout: cfg.Timeout}}
}

// Name reports the endpoint's kind, for the health check.
func (c *Client) Name() string {
	if c.cfg.Protocol == "openai" {
		if c.cfg.Model != "" {
			return "openai:" + c.cfg.Model
		}
		return "openai"
	}
	return "deepseek:asr"
}

// Transcribe uploads the WAV bytes.
//
// DeepSeek's API decides the language from the audio, so language is ignored
// there; an OpenAI-compatible endpoint is given it as a hint.
func (c *Client) Transcribe(ctx context.Context, wav []byte, language string) (Result, error) {
	return c.TranscribeNamed(ctx, "speech.wav", wav, language)
}

// TranscribeNamed uploads audio under filename. Telegram voice notes are
// Ogg/Opus; the extension is what an OpenAI-compatible endpoint uses to pick
// a decoder, so the caller passes the name the file actually has.
func (c *Client) TranscribeNamed(ctx context.Context, filename string, wav []byte, language string) (Result, error) {
	if !c.cfg.Enabled() {
		return Result{}, ErrNotConfigured
	}
	if len(wav) == 0 {
		return Result{}, errors.New("asr: empty recording")
	}
	// DeepSeek caps a file at 8 MiB and 120 seconds; refuse early rather than
	// spending the upload.
	if len(wav) > 8<<20 {
		return Result{}, errors.New("asr: the recording is over the 8 MiB limit")
	}
	if strings.TrimSpace(filename) == "" {
		filename = "speech.wav"
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", filename)
	if err != nil {
		return Result{}, err
	}
	if _, err := part.Write(wav); err != nil {
		return Result{}, err
	}
	if c.cfg.Protocol == "openai" {
		if c.cfg.Model != "" {
			_ = mw.WriteField("model", c.cfg.Model)
		}
		if language != "" {
			_ = mw.WriteField("language", normalizeLanguage(language))
		}
		_ = mw.WriteField("response_format", "json")
	}
	if err := mw.Close(); err != nil {
		return Result{}, err
	}

	endpoint := c.cfg.BaseURL + "/v1/tools/asr"
	if c.cfg.Protocol == "openai" {
		endpoint = c.cfg.BaseURL + "/audio/transcriptions"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &body)
	if err != nil {
		return Result{}, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if c.cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	}
	res, err := c.hc.Do(req)
	if err != nil {
		return Result{}, err
	}
	defer res.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return Result{}, err
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return Result{}, fmt.Errorf("asr: upstream %s: %s", res.Status, truncate(string(payload), 300))
	}
	// DeepSeek answers {"request_id","text","duration_ms"}; an OpenAI-compatible
	// endpoint answers {"text"}.
	var answer struct {
		Text       string `json:"text"`
		DurationMs int    `json:"duration_ms"`
		Error      *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(payload, &answer); err != nil {
		return Result{}, fmt.Errorf("asr: decode the answer: %w", err)
	}
	if answer.Error != nil && answer.Error.Message != "" {
		return Result{}, fmt.Errorf("asr: upstream: %s", answer.Error.Message)
	}
	text := strings.TrimSpace(answer.Text)
	if text == "" {
		return Result{}, errors.New("asr: the recording held no speech")
	}
	return Result{Text: text, DurationMs: answer.DurationMs, Service: c.Name()}, nil
}

// normalizeLanguage reduces a locale to the ISO 639-1 code a recognizer
// expects: "zh-Hans" and "zh-CN" become "zh".
func normalizeLanguage(locale string) string {
	locale = strings.ToLower(strings.TrimSpace(locale))
	if locale == "" {
		return ""
	}
	if base, _, ok := strings.Cut(locale, "-"); ok {
		return base
	}
	return locale
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
