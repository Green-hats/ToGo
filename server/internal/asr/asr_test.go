package asr

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// wav is a minimal 16-bit PCM WAV file, enough to upload.
var wav = append([]byte("RIFF\x24\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x80\x3e\x00\x00\x00\x7d\x00\x00\x02\x00\x10\x00data\x00\x00\x00\x00"), make([]byte, 8000)...)

func TestTranscribeDeepSeek(t *testing.T) {
	var gotPath, gotAuth, gotField string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("multipart: %v", err)
		}
		file, header, err := r.FormFile("file")
		if err != nil {
			t.Errorf("file field: %v", err)
			return
		}
		defer file.Close()
		gotField = header.Filename
		body, _ := io.ReadAll(file)
		if len(body) != len(wav) {
			t.Errorf("uploaded %d bytes, want %d", len(body), len(wav))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"request_id": "abc", "text": " 明天下午三点开会 ", "duration_ms": 3200,
		})
	}))
	defer server.Close()

	client := New(Config{BaseURL: server.URL, APIKey: "key", Protocol: "deepseek"})
	result, err := client.Transcribe(context.Background(), wav, "")
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "明天下午三点开会" {
		t.Fatalf("text = %q", result.Text)
	}
	if result.DurationMs != 3200 {
		t.Fatalf("duration = %d", result.DurationMs)
	}
	if gotPath != "/v1/tools/asr" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotAuth != "Bearer key" {
		t.Fatalf("authorization = %q", gotAuth)
	}
	if gotField != "speech.wav" {
		t.Fatalf("filename = %q", gotField)
	}
}

func TestTranscribeOpenAICompatible(t *testing.T) {
	var model, language string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/audio/transcriptions" {
			t.Errorf("path = %q", r.URL.Path)
		}
		_ = r.ParseMultipartForm(1 << 20)
		model = r.FormValue("model")
		language = r.FormValue("language")
		_ = json.NewEncoder(w).Encode(map[string]any{"text": "hello"})
	}))
	defer server.Close()

	client := New(Config{BaseURL: server.URL, Model: "whisper-1", Protocol: "openai"})
	result, err := client.Transcribe(context.Background(), wav, "zh-Hans")
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "hello" {
		t.Fatalf("text = %q", result.Text)
	}
	if model != "whisper-1" {
		t.Fatalf("model = %q", model)
	}
	if language != "zh" {
		t.Fatalf("language = %q, a locale should be reduced to its language", language)
	}
}

func TestTranscribeErrors(t *testing.T) {
	if _, err := New(Config{}).Transcribe(context.Background(), wav, ""); err != ErrNotConfigured {
		t.Fatalf("err = %v", err)
	}
	client := New(Config{BaseURL: "http://example.com", APIKey: "k"})
	if _, err := client.Transcribe(context.Background(), nil, ""); err == nil {
		t.Fatal("expected an error for an empty recording")
	}
	if _, err := client.Transcribe(context.Background(), make([]byte, 9<<20), ""); err == nil {
		t.Fatal("expected an error for a recording over the limit")
	}

	quiet := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseMultipartForm(1 << 20)
		_ = json.NewEncoder(w).Encode(map[string]any{"text": "   "})
	}))
	defer quiet.Close()
	if _, err := New(Config{BaseURL: quiet.URL, APIKey: "k"}).Transcribe(context.Background(), wav, ""); err == nil {
		t.Fatal("expected an error for a recording without speech")
	}

	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseMultipartForm(1 << 20)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"message":"busy"}}`))
	}))
	defer failing.Close()
	_, err := New(Config{BaseURL: failing.URL, APIKey: "k"}).Transcribe(context.Background(), wav, "")
	if err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("err = %v", err)
	}
}

func TestNormalizeLanguage(t *testing.T) {
	cases := map[string]string{
		"zh-Hans": "zh",
		"zh-CN":   "zh",
		"en-US":   "en",
		"ja":      "ja",
		"":        "",
	}
	for in, want := range cases {
		if got := normalizeLanguage(in); got != want {
			t.Fatalf("normalizeLanguage(%q) = %q, want %q", in, got, want)
		}
	}
}
