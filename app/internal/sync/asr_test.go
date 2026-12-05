package sync

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTranscribeUploads(t *testing.T) {
	var gotPath, gotAuth string
	var uploaded []byte
	var language string
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("multipart: %v", err)
			return
		}
		language = r.FormValue("language")
		file, header, err := r.FormFile("file")
		if err != nil {
			t.Errorf("file: %v", err)
			return
		}
		defer file.Close()
		if header.Filename != "speech.wav" {
			t.Errorf("filename = %q", header.Filename)
		}
		uploaded, _ = io.ReadAll(file)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"text": "明天下午三点开会", "durationMs": 2100, "service": "deepseek:asr",
		})
	}))
	defer cloud.Close()

	client := &Client{BaseURL: cloud.URL, Token: "token"}
	wav := append([]byte("RIFF"), make([]byte, 4000)...)
	result, err := client.Transcribe(context.Background(), wav, "zh")
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "明天下午三点开会" {
		t.Fatalf("text = %q", result.Text)
	}
	if result.DurationMs != 2100 || result.Service != "deepseek:asr" {
		t.Fatalf("result = %+v", result)
	}
	if gotPath != "/api/v1/asr/transcribe" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotAuth != "Bearer token" {
		t.Fatalf("authorization = %q", gotAuth)
	}
	if language != "zh" {
		t.Fatalf("language = %q", language)
	}
	if len(uploaded) != len(wav) {
		t.Fatalf("uploaded %d bytes, want %d", len(uploaded), len(wav))
	}
}

func TestTranscribeWithoutToken(t *testing.T) {
	client := &Client{BaseURL: "http://example.com"}
	if _, err := client.Transcribe(context.Background(), []byte("x"), ""); err != ErrSignedOut {
		t.Fatalf("err = %v", err)
	}
}

func TestTranscribeSurfacesTheServersMessage(t *testing.T) {
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseMultipartForm(1 << 20)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"code":"upstream","message":"服务器还没有配置语音识别。"}`))
	}))
	defer cloud.Close()
	client := &Client{BaseURL: cloud.URL, Token: "token"}
	_, err := client.Transcribe(context.Background(), []byte("x"), "")
	if err == nil || err.Error() != "服务器还没有配置语音识别。" {
		t.Fatalf("err = %v", err)
	}
}
