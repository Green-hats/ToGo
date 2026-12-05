package config

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"togo/server/internal/provider"
	"togo/shared"
)

func TestExpand(t *testing.T) {
	lookup := lookupOf(map[string]string{"HOST": "api.example.com", "EMPTY": "  ", "SECRET": "${OTHER}"})
	cases := []struct {
		in      string
		want    string
		wantErr string
	}{
		{in: "plain", want: "plain"},
		{in: "https://${HOST}/v1", want: "https://api.example.com/v1"},
		{in: "${MISSING}", wantErr: "MISSING is not set"},
		{in: "${MISSING:-}", want: ""},
		{in: "${MISSING:-fallback}", want: "fallback"},
		{in: "${EMPTY:-fallback}", want: "fallback"},
		{in: "${HOST:-fallback}", want: "api.example.com"},
		{in: "${SECRET}", want: "${OTHER}"},
		{in: "${MISSING:-${HOST}}", wantErr: "nested"},
		{in: "${}", wantErr: "malformed"},
		{in: "${1BAD}", wantErr: "malformed"},
		{in: "a${MISSING}b${ALSO}", wantErr: "MISSING"},
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			got, err := expand(tc.in, lookup)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("expand(%q) = %q, %v", tc.in, got, err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("expand(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
			}
		})
	}
}

func TestDefaultsWhenNoFile(t *testing.T) {
	s := mustLoad(t, Source{Dir: t.TempDir()})
	if s.LoadedFrom != "" {
		t.Fatalf("loaded from %q", s.LoadedFrom)
	}
	if s.Listen != ":8080" || s.DB != "togo.db" || s.Secret != "" || s.AllowSignup || s.SignupToken != "" {
		t.Fatalf("server settings = %+v", s)
	}
	if s.AIPerDay != 200 || s.ASRPerDay != 200 {
		t.Fatalf("quotas = %d %d", s.AIPerDay, s.ASRPerDay)
	}
	if s.AI.Provider != provider.ProviderDeepSeek || s.AI.BaseURL != provider.DeepSeekBaseURL || s.AI.Model != provider.DeepSeekModel || s.AI.APIKey != "" {
		t.Fatalf("ai = %+v", s.AI)
	}
	if s.ASR.Provider != provider.ProviderDeepSeek || s.ASR.BaseURL != provider.DeepSeekBaseURL || s.ASR.Model != "" || s.ASR.APIKey != "" {
		t.Fatalf("asr = %+v", s.ASR)
	}
}

func TestLegacyEnvironment(t *testing.T) {
	s := mustLoad(t, Source{
		Dir: t.TempDir(),
		Lookup: lookupOf(map[string]string{
			"TOGO_ADDR":         ":9090",
			"TOGO_DB":           "/var/lib/togo/togo.db",
			"TOGO_SECRET":       "s3cret",
			"TOGO_OPEN_SIGNUP":  "true",
			"TOGO_SIGNUP_TOKEN": "invite",
			"TOGO_AI_API_KEY":   "sk-ai",
			"TOGO_AI_MODEL":     "deepseek-chat",
			"TOGO_ASR_PROTOCOL": "openai",
			"TOGO_ASR_BASE_URL": "http://127.0.0.1:9000/v1",
			"TOGO_ASR_MODEL":    "whisper.cpp",
			"TOGO_ASR_API_KEY":  "sk-asr",
			"TOGO_AI_PER_DAY":   "15",
			"TOGO_ASR_PER_DAY":  "16",
		}),
	})
	if s.Listen != ":9090" || s.DB != "/var/lib/togo/togo.db" || s.Secret != "s3cret" || !s.AllowSignup || s.SignupToken != "invite" {
		t.Fatalf("server settings = %+v", s)
	}
	if s.AI.APIKey != "sk-ai" || s.AI.Model != "deepseek-chat" || s.AI.Provider != provider.ProviderDeepSeek {
		t.Fatalf("ai = %+v", s.AI)
	}
	if s.ASR.Provider != provider.ProviderOpenAI || s.ASR.BaseURL != "http://127.0.0.1:9000/v1" || s.ASR.Model != "whisper.cpp" || s.ASR.APIKey != "sk-asr" {
		t.Fatalf("asr = %+v", s.ASR)
	}
	if s.AIPerDay != 15 || s.ASRPerDay != 16 {
		t.Fatalf("quotas = %d %d", s.AIPerDay, s.ASRPerDay)
	}
	for _, note := range s.Notes {
		if strings.Contains(note.Text, "using the") {
			t.Fatalf("different providers must not share keys: %+v", s.Notes)
		}
	}
}

func TestOneKeyCoversBothDeepSeek(t *testing.T) {
	s := mustLoad(t, Source{Dir: t.TempDir(), Lookup: lookupOf(map[string]string{"TOGO_AI_API_KEY": "sk-one"})})
	if s.AI.APIKey != "sk-one" || s.ASR.APIKey != "sk-one" {
		t.Fatalf("keys ai=%q asr=%q", s.AI.APIKey, s.ASR.APIKey)
	}
	if len(s.Notes) != 1 || s.Notes[0].Warn || !strings.Contains(s.Notes[0].Text, "deepseek") {
		t.Fatalf("notes = %+v", s.Notes)
	}
}

func TestSearchOrder(t *testing.T) {
	dir := t.TempDir()
	writeYAML(t, dir, "config.yaml", "listen: \":1\"\n")
	s := mustLoad(t, Source{Dir: dir})
	if s.Listen != ":1" || filepath.Base(s.LoadedFrom) != "config.yaml" {
		t.Fatalf("listen %s from %s", s.Listen, s.LoadedFrom)
	}

	writeYAML(t, dir, "togo.yaml", "listen: \":2\"\n")
	s = mustLoad(t, Source{Dir: dir})
	if s.Listen != ":2" || filepath.Base(s.LoadedFrom) != "togo.yaml" {
		t.Fatalf("listen %s from %s", s.Listen, s.LoadedFrom)
	}
}

func TestExplicitFileAndEnvConfig(t *testing.T) {
	dir := t.TempDir()
	chosen := writeYAML(t, dir, "chosen.yaml", "listen: \":7\"\n")
	writeYAML(t, dir, "togo.yaml", "listen: \":8\"\n")

	s := mustLoad(t, Source{Path: chosen, Dir: dir, Lookup: lookupOf(map[string]string{"TOGO_CONFIG": filepath.Join(dir, "togo.yaml")})})
	if s.Listen != ":7" {
		t.Fatalf("explicit path should beat TOGO_CONFIG, listen = %s", s.Listen)
	}

	s = mustLoad(t, Source{Dir: dir, Lookup: lookupOf(map[string]string{"TOGO_CONFIG": chosen})})
	if s.Listen != ":7" || s.LoadedFrom != chosen {
		t.Fatalf("TOGO_CONFIG listen %s from %s", s.Listen, s.LoadedFrom)
	}

	_, err := Load(Source{Path: filepath.Join(dir, "missing.yaml")})
	if err == nil || !strings.Contains(err.Error(), "file not found") {
		t.Fatalf("err = %v", err)
	}
	_, err = Load(Source{Dir: dir, Lookup: lookupOf(map[string]string{"TOGO_CONFIG": filepath.Join(dir, "also-missing.yaml")})})
	if err == nil || !strings.Contains(err.Error(), "file not found") {
		t.Fatalf("err = %v", err)
	}
	_, err = Load(Source{Path: dir})
	if err == nil || !strings.Contains(err.Error(), "directory") {
		t.Fatalf("err = %v", err)
	}
}

func TestFlagOverridesEnvOverridesFile(t *testing.T) {
	dir := t.TempDir()
	path := writeYAML(t, dir, "togo.yaml", `
listen: ":1"
db: file.db
secret: file-secret
signup:
  open: true
  token: file-token
quotas:
  ai_per_day: 10
ai:
  provider: deepseek
  api_key: file-key
  model: file-model
asr:
  provider: deepseek
  api_key: file-asr
`)
	env := lookupOf(map[string]string{
		"TOGO_ADDR":        ":2",
		"TOGO_SECRET":      "env-secret",
		"TOGO_OPEN_SIGNUP": "false",
		"TOGO_AI_API_KEY":  "env-key",
		"TOGO_AI_PER_DAY":  "20",
	})
	s := mustLoad(t, Source{Path: path, Lookup: env})
	if s.Listen != ":2" || s.Secret != "env-secret" || s.AllowSignup || s.AI.APIKey != "env-key" || s.AIPerDay != 20 {
		t.Fatalf("env did not override the file: %+v", s)
	}
	// A field the environment does not set keeps the file value.
	if s.DB != "file.db" || s.AI.Model != "file-model" || s.SignupToken != "file-token" || s.ASR.APIKey != "file-asr" {
		t.Fatalf("file values were dropped: %+v", s)
	}

	addr, secret, model := ":3", "flag-secret", "flag-model"
	open := true
	perDay := 4
	s = mustLoad(t, Source{
		Path:   path,
		Lookup: env,
		Flags: Overrides{
			Listen:     &addr,
			Secret:     &secret,
			OpenSignup: &open,
			AIModel:    &model,
			AIPerDay:   &perDay,
		},
	})
	if s.Listen != ":3" || s.Secret != "flag-secret" || !s.AllowSignup || s.AI.Model != "flag-model" || s.AIPerDay != 4 {
		t.Fatalf("flags did not win: %+v", s)
	}
	// The flag did not mention the key, so the environment still wins over the file.
	if s.AI.APIKey != "env-key" {
		t.Fatalf("key = %q", s.AI.APIKey)
	}
}

func TestKeySources(t *testing.T) {
	dir := t.TempDir()
	path := writeYAML(t, dir, "togo.yaml", `
ai:
  api_key: "${TOGO_AI_API_KEY:-}"
  api_key_env: DEEPSEEK_API_KEY
asr:
  provider: deepseek
`)
	s := mustLoad(t, Source{Path: path, Lookup: lookupOf(map[string]string{"DEEPSEEK_API_KEY": "from-env-name"})})
	if s.AI.APIKey != "from-env-name" || s.ASR.APIKey != "from-env-name" {
		t.Fatalf("keys ai=%q asr=%q", s.AI.APIKey, s.ASR.APIKey)
	}

	// A non-empty api_key wins over api_key_env. The well-known TOGO_* variable
	// then wins over both, which is how a deployed secret overrides a file.
	path = writeYAML(t, dir, "togo.yaml", `
ai:
  api_key: from-file
  api_key_env: DEEPSEEK_API_KEY
`)
	s = mustLoad(t, Source{Path: path, Lookup: lookupOf(map[string]string{"DEEPSEEK_API_KEY": "from-env-name"})})
	if s.AI.APIKey != "from-file" {
		t.Fatalf("key = %q", s.AI.APIKey)
	}
	s = mustLoad(t, Source{Path: path, Lookup: lookupOf(map[string]string{
		"DEEPSEEK_API_KEY": "from-env-name",
		"TOGO_AI_API_KEY":  "from-togo",
	})})
	if s.AI.APIKey != "from-togo" {
		t.Fatalf("key = %q", s.AI.APIKey)
	}

	path = writeYAML(t, dir, "togo.yaml", "ai:\n  api_key_env: DEEPSEEK_API_KEY\n")
	s = mustLoad(t, Source{Path: path})
	if s.AI.APIKey != "" {
		t.Fatalf("key = %q", s.AI.APIKey)
	}
	if len(s.Notes) != 1 || !s.Notes[0].Warn || !strings.Contains(s.Notes[0].Text, "DEEPSEEK_API_KEY") {
		t.Fatalf("notes = %+v", s.Notes)
	}

	path = writeYAML(t, dir, "togo.yaml", "ai:\n  api_key_env: \"not a name\"\n")
	errText := mustFail(t, Source{Path: path})
	if !strings.Contains(errText, "api_key_env") {
		t.Fatalf("err = %s", errText)
	}
}

func TestKeySharingFollowsProvider(t *testing.T) {
	dir := t.TempDir()
	same := writeYAML(t, dir, "same.yaml", `
ai:
  provider: openai
  api_key: sk-shared
asr:
  provider: openai
`)
	s := mustLoad(t, Source{Path: same})
	if s.ASR.APIKey != "sk-shared" || s.ASR.Model != provider.OpenAIASRModel || s.AI.Model != provider.OpenAIChatModel {
		t.Fatalf("shared openai = ai %+v asr %+v", s.AI, s.ASR)
	}

	split := writeYAML(t, dir, "split.yaml", `
ai:
  provider: deepseek
  api_key: sk-deep
asr:
  provider: openai
`)
	s = mustLoad(t, Source{Path: split})
	if s.ASR.APIKey != "" || s.ASR.BaseURL != provider.OpenAIBaseURL {
		t.Fatalf("asr = %+v", s.ASR)
	}

	off := writeYAML(t, dir, "off.yaml", `
ai:
  provider: none
asr:
  provider: None
`)
	s = mustLoad(t, Source{Path: off})
	if s.AI.Provider != provider.ProviderNone || s.ASR.Provider != provider.ProviderNone {
		t.Fatalf("providers = %s %s", s.AI.Provider, s.ASR.Provider)
	}
	if len(s.Notes) != 0 {
		t.Fatalf("notes = %+v", s.Notes)
	}
}

func TestValidationAggregates(t *testing.T) {
	dir := t.TempDir()
	path := writeYAML(t, dir, "togo.yaml", `
listen: ""
db: ""
secret: "${TOGO_SECRET}"
quotas:
  ai_per_day: -1
  asr_per_day: -2
ai:
  provider: nope
  base_url: not-a-url
  api_key: sk-super-secret
  options:
    temperature: 9
    nope: true
asr:
  provider: openai
  base_url: ftp://files.example.com/a
  options:
    language: zh
`)
	errText := mustFail(t, Source{Path: path, Lookup: lookupOf(map[string]string{
		"TOGO_OPEN_SIGNUP": "maybe",
		"TOGO_AI_PER_DAY":  "lots",
	})})
	for _, want := range []string{
		"listen: is empty",
		"db: is empty",
		"TOGO_SECRET is not set",
		"quotas.ai_per_day",
		"quotas.asr_per_day",
		"TOGO_OPEN_SIGNUP",
		"TOGO_AI_PER_DAY",
		"ai.provider: unknown",
		"ai.base_url",
		"cannot check options",
		"asr.base_url",
		"asr.options.language",
		"deepseek, none, openai",
	} {
		if !strings.Contains(errText, want) {
			t.Errorf("missing %q in\n%s", want, errText)
		}
	}
	if strings.Contains(errText, "sk-super-secret") {
		t.Fatalf("error includes the api key:\n%s", errText)
	}
}

func TestUnknownFieldAndTimeout(t *testing.T) {
	dir := t.TempDir()
	path := writeYAML(t, dir, "togo.yaml", "adress: \":8080\"\n")
	errText := mustFail(t, Source{Path: path})
	if !strings.Contains(errText, "unknown field") || !strings.Contains(errText, "adress") {
		t.Fatalf("err = %s", errText)
	}

	path = writeYAML(t, dir, "togo.yaml", "ai:\n  timeout: 0s\n")
	errText = mustFail(t, Source{Path: path})
	if !strings.Contains(errText, "timeout") || !strings.Contains(errText, "positive") {
		t.Fatalf("err = %s", errText)
	}

	path = writeYAML(t, dir, "togo.yaml", "ai:\n  timeout: 45\nasr:\n  timeout: 1m30s\n")
	s := mustLoad(t, Source{Path: path})
	if s.AI.Timeout != 45*time.Second || s.ASR.Timeout != 90*time.Second {
		t.Fatalf("timeouts ai=%s asr=%s", s.AI.Timeout, s.ASR.Timeout)
	}

	path = writeYAML(t, dir, "empty.yaml", "")
	s = mustLoad(t, Source{Path: path})
	if s.Listen != ":8080" || s.LoadedFrom != path {
		t.Fatalf("empty file = %+v", s)
	}
}

func TestQuotasZeroMeansDefault(t *testing.T) {
	dir := t.TempDir()
	path := writeYAML(t, dir, "togo.yaml", "quotas:\n  ai_per_day: 0\n  asr_per_day: 9\n")
	s := mustLoad(t, Source{Path: path})
	if s.AIPerDay != 200 || s.ASRPerDay != 9 {
		t.Fatalf("quotas = %d %d", s.AIPerDay, s.ASRPerDay)
	}
}

func TestExampleConfig(t *testing.T) {
	path := filepath.Join("..", "..", "togo.example.yaml")
	s := mustLoad(t, Source{Path: path})
	if s.Listen != ":8080" || s.DB != "togo.db" || s.Secret != "" || s.AllowSignup || s.SignupToken != "" {
		t.Fatalf("example server settings = %+v", s)
	}
	if s.AI.Provider != provider.ProviderDeepSeek || s.ASR.Provider != provider.ProviderDeepSeek {
		t.Fatalf("providers = %s %s", s.AI.Provider, s.ASR.Provider)
	}
	if s.AI.APIKey != "" || s.ASR.APIKey != "" {
		t.Fatalf("example embedded a key: ai=%q asr=%q", s.AI.APIKey, s.ASR.APIKey)
	}
	if s.AI.Model != provider.DeepSeekModel || s.AI.BaseURL != provider.DeepSeekBaseURL {
		t.Fatalf("ai = %+v", s.AI)
	}
	if s.AI.Timeout != 45*time.Second || s.ASR.Timeout != 90*time.Second {
		t.Fatalf("timeouts ai=%s asr=%s", s.AI.Timeout, s.ASR.Timeout)
	}
	if s.AI.Options["temperature"] != 0.2 || s.AI.Options["max_tokens"] != 1200 {
		t.Fatalf("options = %#v", s.AI.Options)
	}
	if len(s.Notes) != 0 {
		t.Fatalf("notes = %+v", s.Notes)
	}

	s = mustLoad(t, Source{Path: path, Lookup: lookupOf(map[string]string{"TOGO_AI_API_KEY": "sk-example", "TOGO_SECRET": "shhh"})})
	if s.Secret != "shhh" || s.AI.APIKey != "sk-example" || s.ASR.APIKey != "sk-example" {
		t.Fatalf("expanded example = secret %q ai %q asr %q", s.Secret, s.AI.APIKey, s.ASR.APIKey)
	}
}

func TestLoadedSettingsSelectProvider(t *testing.T) {
	var gotPath, gotModel string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if strings.Contains(r.Header.Get("Content-Type"), "multipart/") {
			_ = r.ParseMultipartForm(1 << 20)
			gotModel = r.FormValue("model")
			_ = json.NewEncoder(w).Encode(map[string]any{"text": "hello"})
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(raw, &body)
		gotModel = body.Model
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": body.Model,
			"choices": []any{
				map[string]any{"message": map[string]any{"content": `{"drafts":[{"title":"hello"}]}`}},
			},
		})
	}))
	defer server.Close()

	dir := t.TempDir()
	path := writeYAML(t, dir, "togo.yaml", `
ai:
  provider: openai
  base_url: "`+server.URL+`"
  api_key: sk-test
  model: gpt-test
  options:
    temperature: 0
asr:
  provider: deepseek
  base_url: "`+server.URL+`"
  api_key_env: ASR_KEY
`)
	s := mustLoad(t, Source{Path: path, Lookup: lookupOf(map[string]string{"ASR_KEY": "sk-asr"})})
	ai, err := provider.NewAI(s.AI)
	if err != nil || ai == nil {
		t.Fatalf("ai = %v, %v", ai, err)
	}
	if _, err := ai.Analyze(context.Background(), shared.AnalyzeRequest{Text: "hello"}); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/chat/completions" || gotModel != "gpt-test" {
		t.Fatalf("ai path %s model %s", gotPath, gotModel)
	}

	speech, err := provider.NewASR(s.ASR)
	if err != nil || speech == nil {
		t.Fatalf("asr = %v, %v", speech, err)
	}
	if _, err := speech.Transcribe(context.Background(), []byte("wav"), ""); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/v1/tools/asr" || gotModel != "" {
		t.Fatalf("asr path %s model %q", gotPath, gotModel)
	}
}

func TestParseArgs(t *testing.T) {
	inv, err := parseArgs(nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if inv.ConfigSet || inv.ConfigPath != "" || inv.Flags != (Overrides{}) {
		t.Fatalf("empty args = %+v", inv)
	}

	inv, err = parseArgs([]string{
		"-config", "togo.yaml",
		"-addr", ":9",
		"-open-signup=false",
		"-ai-per-day", "4",
		"-asr-protocol", "openai",
	}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !inv.ConfigSet || inv.ConfigPath != "togo.yaml" {
		t.Fatalf("config = %+v", inv)
	}
	if inv.Flags.Listen == nil || *inv.Flags.Listen != ":9" || inv.Flags.DB != nil {
		t.Fatalf("flags = %+v", inv.Flags)
	}
	if inv.Flags.OpenSignup == nil || *inv.Flags.OpenSignup {
		t.Fatal("open-signup should be explicitly false")
	}
	if inv.Flags.AIPerDay == nil || *inv.Flags.AIPerDay != 4 {
		t.Fatalf("ai-per-day = %v", inv.Flags.AIPerDay)
	}
	if inv.Flags.ASRProvider == nil || *inv.Flags.ASRProvider != "openai" {
		t.Fatalf("asr provider = %v", inv.Flags.ASRProvider)
	}

	inv, err = parseArgs([]string{"-asr-provider", "deepseek", "-asr-protocol", "openai"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if inv.Flags.ASRProvider == nil || *inv.Flags.ASRProvider != "deepseek" {
		t.Fatalf("provider flag should win, got %v", inv.Flags.ASRProvider)
	}

	if _, err := parseArgs([]string{"-h"}, io.Discard); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("help err = %v", err)
	}
	if _, err := parseArgs([]string{"-nope"}, io.Discard); err == nil {
		t.Fatal("expected an unknown flag to fail")
	}
	if _, err := parseArgs([]string{"extra"}, io.Discard); err == nil || !strings.Contains(err.Error(), "unexpected") {
		t.Fatalf("err = %v", err)
	}
	if _, err := parseArgs([]string{"-config="}, io.Discard); err == nil || !strings.Contains(err.Error(), "-config") {
		t.Fatalf("err = %v", err)
	}
}

func TestParseArgsFeedsLoad(t *testing.T) {
	dir := t.TempDir()
	path := writeYAML(t, dir, "togo.yaml", "listen: \":1\"\nai:\n  provider: deepseek\n  api_key: file-key\n")
	inv, err := parseArgs([]string{"-config", path, "-addr", ":2", "-asr-protocol", "openai", "-ai-per-day", "7"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	s := mustLoad(t, Source{
		Path:   inv.ConfigPath,
		Flags:  inv.Flags,
		Lookup: lookupOf(map[string]string{"TOGO_ADDR": ":3"}),
	})
	if s.Listen != ":2" || s.ASR.Provider != provider.ProviderOpenAI || s.AIPerDay != 7 || s.AI.APIKey != "file-key" {
		t.Fatalf("settings = %+v asr %+v", s, s.ASR)
	}
	if s.ASR.BaseURL != provider.OpenAIBaseURL || s.ASR.Model != provider.OpenAIASRModel {
		t.Fatalf("openai defaults were not applied: %+v", s.ASR)
	}
}

func TestBlankEnvironmentDoesNotOverride(t *testing.T) {
	s := mustLoad(t, Source{Dir: t.TempDir(), Lookup: lookupOf(map[string]string{"TOGO_ADDR": "   ", "TOGO_AI_API_KEY": ""})})
	if s.Listen != ":8080" || s.AI.APIKey != "" {
		t.Fatalf("blank env overrode defaults: %+v", s)
	}
}

func TestTelegramTokenSources(t *testing.T) {
	dir := t.TempDir()
	path := writeYAML(t, dir, "togo.yaml", `
telegram:
  token: "${TOGO_TELEGRAM_TOKEN:-}"
  token_env: BOT_TOKEN
  poll_timeout: 25s
`)
	s := mustLoad(t, Source{Path: path, Lookup: lookupOf(map[string]string{"BOT_TOKEN": "from-env"})})
	if s.Telegram.Token != "from-env" || s.Telegram.PollTimeout != 25*time.Second {
		t.Fatalf("telegram = %+v", s.Telegram)
	}
	s = mustLoad(t, Source{Path: path, Lookup: lookupOf(map[string]string{
		"TOGO_TELEGRAM_TOKEN": "override",
		"BOT_TOKEN":           "from-env",
	})})
	if s.Telegram.Token != "override" {
		t.Fatalf("env override = %q", s.Telegram.Token)
	}
	flagToken := "flag-token"
	s = mustLoad(t, Source{
		Path:   path,
		Flags:  Overrides{TelegramToken: &flagToken},
		Lookup: lookupOf(map[string]string{"TOGO_TELEGRAM_TOKEN": "override", "BOT_TOKEN": "from-env"}),
	})
	if s.Telegram.Token != "flag-token" {
		t.Fatalf("flag = %q", s.Telegram.Token)
	}

	bad := writeYAML(t, dir, "bad.yaml", "telegram:\n  poll_timeout: 2m\n")
	if _, err := Load(Source{Path: bad}); err == nil {
		t.Fatal("a poll longer than 50s should fail")
	}
}

func TestFileTooLarge(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "togo.yaml")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxConfigBytes + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	_, err = Load(Source{Path: path})
	if err == nil || !strings.Contains(err.Error(), "larger") {
		t.Fatalf("err = %v", err)
	}
}

func lookupOf(m map[string]string) Lookup {
	return func(key string) (string, bool) {
		v, ok := m[key]
		return v, ok
	}
}

func writeYAML(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func mustLoad(t *testing.T, src Source) Settings {
	t.Helper()
	s, err := Load(src)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return s
}

func mustFail(t *testing.T, src Source) string {
	t.Helper()
	_, err := Load(src)
	if err == nil {
		t.Fatal("expected Load to fail")
	}
	return err.Error()
}
