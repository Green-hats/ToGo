package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"togo/server/internal/asr"
	"togo/shared"
)

func TestSelectChatProvider(t *testing.T) {
	var gotPath, gotAuth, gotModel string
	var gotTemp float64
	var gotMax int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			Model       string  `json:"model"`
			Temperature float64 `json:"temperature"`
			MaxTokens   int     `json:"max_tokens"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		gotModel, gotTemp, gotMax = body.Model, body.Temperature, body.MaxTokens
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": body.Model,
			"choices": []any{
				map[string]any{"message": map[string]any{"content": `{"drafts":[{"title":"开会"}],"reply":"好"}`}},
			},
		})
	}))
	defer server.Close()

	cases := []struct {
		name   string
		ep     Endpoint
		model  string
		temp   float64
		maxTok int
	}{
		{
			name: "deepseek defaults",
			ep:   Endpoint{Provider: ProviderDeepSeek, BaseURL: server.URL, APIKey: "sk-deep"},
			// The test server replaces the default base URL; the model still
			// comes from the provider default.
			model:  DeepSeekModel,
			temp:   0.2,
			maxTok: 1200, // the chat client fills this when the config leaves it empty
		},
		{
			name: "openai with options",
			ep: Endpoint{
				Provider: "OpenAI",
				BaseURL:  server.URL,
				APIKey:   "sk-oa",
				Model:    "gpt-4.1-mini",
				Options:  map[string]any{"temperature": 0.7, "max_tokens": 40},
			},
			model:  "gpt-4.1-mini",
			temp:   0.7,
			maxTok: 40,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotPath, gotAuth, gotModel = "", "", ""
			gotTemp, gotMax = 0, 0
			client, err := NewAI(tc.ep)
			if err != nil {
				t.Fatal(err)
			}
			if client == nil {
				t.Fatal("expected a client")
			}
			result, err := client.Analyze(context.Background(), shared.AnalyzeRequest{Text: "开会"})
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Drafts) != 1 || result.Drafts[0].Title != "开会" {
				t.Fatalf("result = %+v", result)
			}
			if gotPath != "/chat/completions" {
				t.Fatalf("path = %q", gotPath)
			}
			if gotModel != tc.model {
				t.Fatalf("model = %q, want %q", gotModel, tc.model)
			}
			if gotTemp != tc.temp || gotMax != tc.maxTok {
				t.Fatalf("temperature = %v max_tokens = %d", gotTemp, gotMax)
			}
			if !strings.HasPrefix(gotAuth, "Bearer ") {
				t.Fatalf("authorization = %q", gotAuth)
			}
		})
	}
}

func TestSelectSpeechProvider(t *testing.T) {
	wav := []byte("RIFF....not really parsed")
	var gotPath, gotModel, gotLanguage string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("multipart: %v", err)
		}
		gotModel = r.FormValue("model")
		gotLanguage = r.FormValue("language")
		_ = json.NewEncoder(w).Encode(map[string]any{"text": "明天下午开会", "duration_ms": 1200})
	}))
	defer server.Close()

	t.Run("deepseek", func(t *testing.T) {
		gotPath, gotModel, gotLanguage = "", "", ""
		client, err := NewASR(Endpoint{
			Provider: ProviderDeepSeek, BaseURL: server.URL, APIKey: "sk", Model: "ignored",
		})
		if err != nil {
			t.Fatal(err)
		}
		result, err := client.Transcribe(context.Background(), wav, "zh-CN")
		if err != nil {
			t.Fatal(err)
		}
		if result.Text != "明天下午开会" {
			t.Fatalf("text = %q", result.Text)
		}
		if gotPath != "/v1/tools/asr" {
			t.Fatalf("path = %q", gotPath)
		}
		// DeepSeek's speech API takes no model and no language hint.
		if gotModel != "" || gotLanguage != "" {
			t.Fatalf("model = %q language = %q", gotModel, gotLanguage)
		}
		if client.Name() != "deepseek:asr" {
			t.Fatalf("name = %q", client.Name())
		}
	})

	t.Run("openai", func(t *testing.T) {
		gotPath, gotModel, gotLanguage = "", "", ""
		client, err := NewASR(Endpoint{Provider: ProviderOpenAI, BaseURL: server.URL, APIKey: "sk"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Transcribe(context.Background(), wav, "zh-Hans"); err != nil {
			t.Fatal(err)
		}
		if gotPath != "/audio/transcriptions" {
			t.Fatalf("path = %q", gotPath)
		}
		if gotModel != OpenAIASRModel {
			t.Fatalf("model = %q, want the default %s", gotModel, OpenAIASRModel)
		}
		if gotLanguage != "zh" {
			t.Fatalf("language = %q", gotLanguage)
		}
	})
}

func TestProviderDefaultsAndDisabled(t *testing.T) {
	ep, err := NormalizeAI(Endpoint{})
	if err != nil {
		t.Fatal(err)
	}
	if ep.Provider != ProviderDeepSeek || ep.BaseURL != DeepSeekBaseURL || ep.Model != DeepSeekModel {
		t.Fatalf("ai defaults = %+v", ep)
	}
	speech, err := NormalizeASR(Endpoint{Provider: ProviderOpenAI})
	if err != nil {
		t.Fatal(err)
	}
	if speech.BaseURL != OpenAIBaseURL || speech.Model != OpenAIASRModel {
		t.Fatalf("asr openai defaults = %+v", speech)
	}

	if client, err := NewAI(Endpoint{Provider: ProviderNone, APIKey: "sk"}); err != nil || client != nil {
		t.Fatalf("none = %v, %v", client, err)
	}
	if client, err := NewASR(Endpoint{Provider: ProviderDeepSeek}); err != nil || client != nil {
		t.Fatalf("missing key = %v, %v", client, err)
	}

	if _, err := NormalizeAI(Endpoint{Provider: "missing"}); err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("err = %v", err)
	}
	if _, err := NormalizeAI(Endpoint{
		Provider: ProviderNone,
		Options:  map[string]any{"temperature": 0.2},
	}); err == nil {
		t.Fatal("expected none to reject options")
	}
	if _, err := NormalizeASR(Endpoint{
		Provider: ProviderOpenAI,
		BaseURL:  "ftp://example.com/x",
		Options:  map[string]any{"language": "zh"},
	}); err == nil || !strings.Contains(err.Error(), "base_url") || !strings.Contains(err.Error(), "language") {
		t.Fatalf("err = %v", err)
	}
	if _, err := NormalizeAI(Endpoint{
		Options: map[string]any{"temperature": 3, "max_tokens": 1.5, "typo": true},
	}); err == nil {
		t.Fatal("expected option errors")
	} else {
		for _, want := range []string{"temperature", "max_tokens", "typo"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not mention %s", err, want)
			}
		}
	}
}

func TestRegisterProvider(t *testing.T) {
	reg := NewRegistry()
	err := reg.RegisterAI("local", AIBuilder{
		DefaultBaseURL: "http://127.0.0.1:11434/v1",
		DefaultModel:   "llama",
		New: func(ep Endpoint) (Analyzer, error) {
			return stubAI{name: ep.Model + "@" + ep.BaseURL}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	client, err := reg.NewAI(Endpoint{Provider: "LOCAL", APIKey: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if client.Name() != "llama@http://127.0.0.1:11434/v1" {
		t.Fatalf("name = %q", client.Name())
	}
	if _, err := NewAI(Endpoint{Provider: "local", APIKey: "x"}); err == nil {
		t.Fatal("a provider registered on another registry is not on the default one")
	}

	if err := reg.RegisterAI("local", AIBuilder{New: func(Endpoint) (Analyzer, error) { return nil, nil }}); err == nil {
		t.Fatal("expected a duplicate registration to fail")
	}
	if err := reg.RegisterAI("none", AIBuilder{New: func(Endpoint) (Analyzer, error) { return nil, nil }}); err == nil {
		t.Fatal("expected none to be rejected")
	}
	if err := reg.RegisterASR(" ", ASRBuilder{New: func(Endpoint) (Transcriber, error) { return nil, nil }}); err == nil {
		t.Fatal("expected an empty name to be rejected")
	}
	if err := reg.RegisterAI("broken", AIBuilder{}); err == nil {
		t.Fatal("expected a builder without New to be rejected")
	}

	if err := reg.RegisterASR("cabinet", ASRBuilder{
		DefaultModel: "desk",
		New: func(ep Endpoint) (Transcriber, error) {
			return stubASR{name: ep.Model}, nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	speech, err := reg.NewASR(Endpoint{Provider: "cabinet", BaseURL: "http://127.0.0.1:9", APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := speech.Transcribe(context.Background(), []byte("x"), "")
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "desk" || speech.Name() != "desk" {
		t.Fatalf("result = %+v name = %q", result, speech.Name())
	}
}

type stubAI struct{ name string }

func (s stubAI) Analyze(context.Context, shared.AnalyzeRequest) (shared.AnalyzeResult, error) {
	return shared.AnalyzeResult{}, nil
}
func (s stubAI) Name() string { return s.name }

type stubASR struct{ name string }

func (s stubASR) Transcribe(context.Context, []byte, string) (asr.Result, error) {
	return asr.Result{Text: s.name}, nil
}
func (s stubASR) Name() string { return s.name }
