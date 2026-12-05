// Package config loads the cloud server's settings from a YAML file, then
// lets the environment and explicit flags override them.
//
// Precedence, highest first:
//
//  1. A flag the process was actually started with.
//  2. A TOGO_* environment variable, when it is set and not blank.
//  3. The config file, after ${VAR} expansion.
//  4. Built-in defaults, the same ones the flags used to carry.
//
// A missing default file is not an error: the server then behaves as it did
// when it only read flags and the environment. An explicit path, from -config
// or TOGO_CONFIG, must exist.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"togo/server/internal/provider"
)

const (
	defaultListen = ":8080"
	defaultDB     = "togo.db"
	// defaultDailyQuota matches the cap the HTTP server applies when a quota
	// is left at zero, so a resolved config and a running server agree.
	defaultDailyQuota = 200
	maxConfigBytes    = 1 << 20
)

// Lookup reads one environment variable. ok is false when it is unset.
type Lookup func(string) (string, bool)

// Note is a non-fatal observation about how a setting was resolved, such as
// one provider borrowing the other's API key.
type Note struct {
	// Warn is true when the operator should look: a named variable was unset.
	Warn bool
	Text string
}

// Settings is the server's resolved configuration. Strings are trimmed, the
// provider names are canonical, and empty URLs and models have been filled
// from the provider's defaults.
type Settings struct {
	Listen      string
	DB          string
	Secret      string
	AllowSignup bool
	SignupToken string
	AIPerDay    int
	ASRPerDay   int
	AI          provider.Endpoint
	ASR         provider.Endpoint
	// Telegram is the bot that delivers reminders and accepts tasks. A blank
	// token leaves the feature off: the server still runs, and reminders stay
	// on the devices.
	Telegram Telegram
	// LoadedFrom is the file that was read. Empty means no file was present
	// and only defaults, the environment and flags were used.
	LoadedFrom string
	Notes      []Note
}

// Overrides carries flags the operator actually passed. A nil pointer means
// the flag was left alone, so a file or environment value can stand.
type Overrides struct {
	Listen      *string
	DB          *string
	Secret      *string
	OpenSignup  *bool
	SignupToken *string
	AIProvider  *string
	AIBaseURL   *string
	AIKey       *string
	AIModel     *string
	AIPerDay    *int
	ASRProvider *string
	ASRBaseURL  *string
	ASRKey      *string
	ASRModel    *string
	ASRPerDay   *int
	// TelegramToken overrides telegram.token when the flag was passed.
	TelegramToken *string
}

// Source is everything Load consults.
type Source struct {
	// Path is an explicit config file, from -config. It must exist.
	Path string
	// Dir is where togo.yaml and config.yaml are sought when Path is empty
	// and TOGO_CONFIG is unset. Empty Dir means the working directory.
	Dir    string
	Lookup Lookup
	Flags  Overrides
}

// Error lists everything wrong with a configuration, so the file can be
// fixed in one pass.
type Error struct {
	Path     string
	Problems []string
}

func (e *Error) Error() string {
	where := e.Path
	if where == "" {
		where = "environment"
	}
	if len(e.Problems) == 1 {
		return fmt.Sprintf("config %s: %s", where, e.Problems[0])
	}
	var b strings.Builder
	fmt.Fprintf(&b, "config %s:", where)
	for _, problem := range e.Problems {
		fmt.Fprintf(&b, "\n  - %s", problem)
	}
	return b.String()
}

// Load resolves the settings. A missing default file yields the built-in
// defaults; a missing explicit file, a bad file, or a bad value returns
// an error.
func Load(src Source) (Settings, error) {
	if src.Lookup == nil {
		src.Lookup = func(string) (string, bool) { return "", false }
	}
	path, data, found, err := locate(src)
	if err != nil {
		return Settings{}, err
	}

	settings := defaults()
	var probs []string
	var bits keyEnv
	if found {
		raw, decErr := decodeFile(data)
		if decErr != nil {
			return Settings{}, &Error{Path: path, Problems: decodeProblems(decErr)}
		}
		bits = applyFile(&settings, raw, src.Lookup, &probs)
		settings.LoadedFrom = path
	}
	applyEnv(&settings, src.Lookup, &probs)
	applyFlags(&settings, src.Flags)

	if strings.TrimSpace(settings.Listen) == "" {
		probs = append(probs, "listen: is empty")
	}
	if strings.TrimSpace(settings.DB) == "" {
		probs = append(probs, "db: is empty")
	}
	if settings.AIPerDay < 0 {
		probs = append(probs, "quotas.ai_per_day: must be zero or positive")
	}
	if settings.ASRPerDay < 0 {
		probs = append(probs, "quotas.asr_per_day: must be zero or positive")
	}
	if settings.Telegram.PollTimeout < 0 || settings.Telegram.PollTimeout > 50*time.Second {
		probs = append(probs, "telegram.poll_timeout: must be between 1s and 50s")
	}

	ai, aiErr := provider.NormalizeAI(settings.AI)
	if aiErr != nil {
		probs = append(probs, prefixProblems("ai", aiErr)...)
	} else {
		settings.AI = ai
	}
	asr, asrErr := provider.NormalizeASR(settings.ASR)
	if asrErr != nil {
		probs = append(probs, prefixProblems("asr", asrErr)...)
	} else {
		settings.ASR = asr
	}
	if len(probs) > 0 {
		where := path
		if where == "" {
			where = "environment"
		}
		return Settings{}, &Error{Path: where, Problems: probs}
	}

	// Zero means "the built-in cap", including a file that sets the quota to 0
	// on purpose. Negative values already failed above.
	if settings.AIPerDay == 0 {
		settings.AIPerDay = defaultDailyQuota
	}
	if settings.ASRPerDay == 0 {
		settings.ASRPerDay = defaultDailyQuota
	}
	if settings.Telegram.PollTimeout <= 0 {
		settings.Telegram.PollTimeout = 25 * time.Second
	}
	shareKeys(&settings)
	noteMissingKeyEnv(&settings, bits)
	return settings, nil
}

func defaults() Settings {
	return Settings{
		Listen:    defaultListen,
		DB:        defaultDB,
		AIPerDay:  defaultDailyQuota,
		ASRPerDay: defaultDailyQuota,
		Telegram:  Telegram{PollTimeout: 25 * time.Second},
	}
}

// Telegram is the bot configuration after resolution. Token is empty when the
// feature is off. PollTimeout is how long getUpdates waits; the Bot API allows
// up to 50 seconds.
type Telegram struct {
	Token       string
	PollTimeout time.Duration
}

// keyEnv remembers api_key_env fields so a variable that was named but unset
// can be reported after flags have had a chance to supply the key.
type keyEnv struct {
	aiName, asrName, tgName    string
	aiUnset, asrUnset, tgUnset bool
}

func locate(src Source) (path string, data []byte, found bool, err error) {
	path = strings.TrimSpace(src.Path)
	explicit := path != ""
	if !explicit {
		if v, ok := nonempty(src.Lookup, "TOGO_CONFIG"); ok {
			path = v
			explicit = true
		}
	}
	if explicit {
		data, err = readConfig(path, false)
		if err != nil {
			return path, nil, false, err
		}
		return path, data, true, nil
	}

	dir := src.Dir
	if dir == "" {
		dir, err = os.Getwd()
		if err != nil {
			return "", nil, false, fmt.Errorf("config: working directory: %w", err)
		}
	}
	for _, name := range []string{"togo.yaml", "config.yaml"} {
		candidate := filepath.Join(dir, name)
		data, err = readConfig(candidate, true)
		if err != nil {
			return candidate, nil, false, err
		}
		if data != nil {
			return candidate, data, true, nil
		}
	}
	return "", nil, false, nil
}

func readConfig(path string, optional bool) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		if optional && errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("config: %s: file not found", path)
		}
		return nil, fmt.Errorf("config: %s: %w", path, err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("config: %s: %w", path, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("config: %s: is a directory", path)
	}
	if info.Size() > maxConfigBytes {
		return nil, fmt.Errorf("config: %s: file is larger than %d bytes", path, maxConfigBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxConfigBytes+1))
	if err != nil {
		return nil, fmt.Errorf("config: %s: %w", path, err)
	}
	if len(data) > maxConfigBytes {
		return nil, fmt.Errorf("config: %s: file is larger than %d bytes", path, maxConfigBytes)
	}
	// An empty file is present. Distinguish it from "not found", which is a
	// nil slice, so a searched directory can keep looking.
	if data == nil {
		data = []byte{}
	}
	return data, nil
}

type rawFile struct {
	Listen   *string      `yaml:"listen"`
	DB       *string      `yaml:"db"`
	Secret   *string      `yaml:"secret"`
	Signup   *rawSignup   `yaml:"signup"`
	Quotas   *rawQuotas   `yaml:"quotas"`
	AI       *rawEndpoint `yaml:"ai"`
	ASR      *rawEndpoint `yaml:"asr"`
	Telegram *rawTelegram `yaml:"telegram"`
}

type rawTelegram struct {
	Token       *string          `yaml:"token"`
	TokenEnv    *string          `yaml:"token_env"`
	PollTimeout flexibleDuration `yaml:"poll_timeout"`
}

type rawSignup struct {
	Open  *bool   `yaml:"open"`
	Token *string `yaml:"token"`
}

type rawQuotas struct {
	AIPerDay  *int `yaml:"ai_per_day"`
	ASRPerDay *int `yaml:"asr_per_day"`
}

type rawEndpoint struct {
	Provider  *string          `yaml:"provider"`
	BaseURL   *string          `yaml:"base_url"`
	APIKey    *string          `yaml:"api_key"`
	APIKeyEnv *string          `yaml:"api_key_env"`
	Model     *string          `yaml:"model"`
	Timeout   flexibleDuration `yaml:"timeout"`
	Options   map[string]any   `yaml:"options"`
}

// flexibleDuration accepts "45s", "1m30s", or a number of seconds.
type flexibleDuration struct {
	present bool
	d       time.Duration
}

func (f *flexibleDuration) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind != yaml.ScalarNode {
		return errors.New("timeout: must be a duration (45s, 1m30s) or a number of seconds")
	}
	if value.ShortTag() == "!!null" {
		return nil
	}
	d, err := parseTimeout(value.ShortTag(), value.Value)
	if err != nil {
		return fmt.Errorf("timeout: %w", err)
	}
	if d <= 0 {
		return errors.New("timeout: must be positive")
	}
	f.present = true
	f.d = d
	return nil
}

func parseTimeout(tag, value string) (time.Duration, error) {
	switch tag {
	case "!!int", "!!float":
		return seconds(value)
	default:
		value = strings.TrimSpace(value)
		if value == "" {
			return 0, errors.New("must be a duration (45s, 1m30s) or a number of seconds")
		}
		if d, err := time.ParseDuration(value); err == nil {
			return d, nil
		}
		if d, err := seconds(value); err == nil {
			return d, nil
		}
		return 0, errors.New("must be a duration (45s, 1m30s) or a number of seconds")
	}
}

func seconds(value string) (time.Duration, error) {
	n, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
	if err != nil {
		return 0, err
	}
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, errors.New("must be finite")
	}
	d := time.Duration(n * float64(time.Second))
	if n > 0 && d <= 0 {
		return 0, errors.New("is too large")
	}
	return d, nil
}

func decodeFile(data []byte) (*rawFile, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var raw rawFile
	if err := dec.Decode(&raw); err != nil {
		if errors.Is(err, io.EOF) {
			return &rawFile{}, nil
		}
		return nil, err
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, errors.New("the file has more than one YAML document")
		}
		return nil, err
	}
	return &raw, nil
}

var yamlFieldNotFound = regexp.MustCompile(`field (\S+) not found in type \S+`)

func decodeProblems(err error) []string {
	text := strings.TrimSpace(err.Error())
	text = strings.TrimPrefix(text, "yaml: unmarshal errors:\n")
	text = yamlFieldNotFound.ReplaceAllString(text, `unknown field "$1"`)
	var probs []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		probs = append(probs, "decode: "+line)
	}
	if len(probs) == 0 {
		return []string{"decode: " + err.Error()}
	}
	return probs
}

func applyFile(s *Settings, raw *rawFile, lookup Lookup, probs *[]string) keyEnv {
	var bits keyEnv
	if raw.Listen != nil {
		s.Listen = expandField("listen", *raw.Listen, lookup, probs)
	}
	if raw.DB != nil {
		s.DB = expandField("db", *raw.DB, lookup, probs)
	}
	if raw.Secret != nil {
		s.Secret = expandField("secret", *raw.Secret, lookup, probs)
	}
	if raw.Signup != nil {
		if raw.Signup.Open != nil {
			s.AllowSignup = *raw.Signup.Open
		}
		if raw.Signup.Token != nil {
			s.SignupToken = expandField("signup.token", *raw.Signup.Token, lookup, probs)
		}
	}
	if raw.Quotas != nil {
		if raw.Quotas.AIPerDay != nil {
			s.AIPerDay = *raw.Quotas.AIPerDay
		}
		if raw.Quotas.ASRPerDay != nil {
			s.ASRPerDay = *raw.Quotas.ASRPerDay
		}
	}
	if raw.AI != nil {
		bits.aiName, bits.aiUnset = applyEndpoint(&s.AI, "ai", raw.AI, lookup, probs)
	}
	if raw.ASR != nil {
		bits.asrName, bits.asrUnset = applyEndpoint(&s.ASR, "asr", raw.ASR, lookup, probs)
	}
	if raw.Telegram != nil {
		bits.tgName, bits.tgUnset = applyTelegram(&s.Telegram, raw.Telegram, lookup, probs)
	}
	return bits
}

// applyTelegram copies the telegram section. token_env is read only when
// token is empty, the same way api_key_env works for the model providers.
func applyTelegram(tg *Telegram, raw *rawTelegram, lookup Lookup, probs *[]string) (envName string, unset bool) {
	var token string
	if raw.Token != nil {
		token = expandField("telegram.token", *raw.Token, lookup, probs)
	}
	if raw.TokenEnv != nil {
		envName = expandField("telegram.token_env", *raw.TokenEnv, lookup, probs)
		if envName != "" && !envNamePattern.MatchString(envName) {
			*probs = append(*probs, "telegram.token_env: "+strconv.Quote(envName)+" is not an environment variable name")
			envName = ""
		}
	}
	if token == "" && envName != "" {
		if v, ok := nonempty(lookup, envName); ok {
			token = v
		} else {
			unset = true
		}
	}
	tg.Token = token
	if raw.PollTimeout.present {
		tg.PollTimeout = raw.PollTimeout.d
	}
	return envName, unset
}

var envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// applyEndpoint copies one ai or asr section. It returns the api_key_env name
// and whether that variable was unset, so the caller can warn only when the
// key is still empty after overrides.
func applyEndpoint(ep *provider.Endpoint, label string, raw *rawEndpoint, lookup Lookup, probs *[]string) (envName string, unset bool) {
	if raw.Provider != nil {
		ep.Provider = expandField(label+".provider", *raw.Provider, lookup, probs)
	}
	if raw.BaseURL != nil {
		ep.BaseURL = expandField(label+".base_url", *raw.BaseURL, lookup, probs)
	}
	var key string
	if raw.APIKey != nil {
		key = expandField(label+".api_key", *raw.APIKey, lookup, probs)
	}
	if raw.APIKeyEnv != nil {
		envName = expandField(label+".api_key_env", *raw.APIKeyEnv, lookup, probs)
		if envName != "" && !envNamePattern.MatchString(envName) {
			*probs = append(*probs, label+".api_key_env: "+strconv.Quote(envName)+" is not an environment variable name")
			envName = ""
		}
	}
	if key == "" && envName != "" {
		if v, ok := nonempty(lookup, envName); ok {
			key = v
		} else {
			unset = true
		}
	}
	ep.APIKey = key
	if raw.Model != nil {
		ep.Model = expandField(label+".model", *raw.Model, lookup, probs)
	}
	if raw.Timeout.present {
		ep.Timeout = raw.Timeout.d
	}
	ep.Options = expandOptions(label, raw.Options, lookup, probs)
	return envName, unset
}

func expandOptions(label string, opts map[string]any, lookup Lookup, probs *[]string) map[string]any {
	if len(opts) == 0 {
		return nil
	}
	out := make(map[string]any, len(opts))
	for key, value := range opts {
		text, ok := value.(string)
		if !ok {
			out[key] = value
			continue
		}
		expanded, err := expand(text, lookup)
		if err != nil {
			*probs = append(*probs, label+".options."+key+": "+err.Error())
		}
		out[key] = strings.TrimSpace(expanded)
	}
	return out
}

func applyEnv(s *Settings, lookup Lookup, probs *[]string) {
	overrideString(&s.Listen, "TOGO_ADDR", lookup)
	overrideString(&s.DB, "TOGO_DB", lookup)
	overrideString(&s.Secret, "TOGO_SECRET", lookup)
	overrideBool(&s.AllowSignup, "TOGO_OPEN_SIGNUP", lookup, probs)
	overrideString(&s.SignupToken, "TOGO_SIGNUP_TOKEN", lookup)

	overrideString(&s.AI.Provider, "TOGO_AI_PROVIDER", lookup)
	overrideString(&s.AI.BaseURL, "TOGO_AI_BASE_URL", lookup)
	overrideString(&s.AI.APIKey, "TOGO_AI_API_KEY", lookup)
	overrideString(&s.AI.Model, "TOGO_AI_MODEL", lookup)
	overrideInt(&s.AIPerDay, "TOGO_AI_PER_DAY", lookup, probs)

	// TOGO_ASR_PROVIDER is the current name. TOGO_ASR_PROTOCOL is the older
	// flag's environment variable and still selects the same thing, but only
	// when the new name is unset, so the two cannot fight.
	if _, ok := nonempty(lookup, "TOGO_ASR_PROVIDER"); ok {
		overrideString(&s.ASR.Provider, "TOGO_ASR_PROVIDER", lookup)
	} else {
		overrideString(&s.ASR.Provider, "TOGO_ASR_PROTOCOL", lookup)
	}
	overrideString(&s.ASR.BaseURL, "TOGO_ASR_BASE_URL", lookup)
	overrideString(&s.ASR.APIKey, "TOGO_ASR_API_KEY", lookup)
	overrideString(&s.ASR.Model, "TOGO_ASR_MODEL", lookup)
	overrideInt(&s.ASRPerDay, "TOGO_ASR_PER_DAY", lookup, probs)
	overrideString(&s.Telegram.Token, "TOGO_TELEGRAM_TOKEN", lookup)
}

func applyFlags(s *Settings, fl Overrides) {
	setString(&s.Listen, fl.Listen)
	setString(&s.DB, fl.DB)
	setString(&s.Secret, fl.Secret)
	if fl.OpenSignup != nil {
		s.AllowSignup = *fl.OpenSignup
	}
	setString(&s.SignupToken, fl.SignupToken)
	setString(&s.AI.Provider, fl.AIProvider)
	setString(&s.AI.BaseURL, fl.AIBaseURL)
	setString(&s.AI.APIKey, fl.AIKey)
	setString(&s.AI.Model, fl.AIModel)
	if fl.AIPerDay != nil {
		s.AIPerDay = *fl.AIPerDay
	}
	setString(&s.ASR.Provider, fl.ASRProvider)
	setString(&s.ASR.BaseURL, fl.ASRBaseURL)
	setString(&s.ASR.APIKey, fl.ASRKey)
	setString(&s.ASR.Model, fl.ASRModel)
	if fl.ASRPerDay != nil {
		s.ASRPerDay = *fl.ASRPerDay
	}
	setString(&s.Telegram.Token, fl.TelegramToken)
}

func setString(dst *string, src *string) {
	if src != nil {
		*dst = strings.TrimSpace(*src)
	}
}

func overrideString(dst *string, key string, lookup Lookup) {
	if v, ok := nonempty(lookup, key); ok {
		*dst = v
	}
}

func overrideBool(dst *bool, key string, lookup Lookup, probs *[]string) {
	v, ok := nonempty(lookup, key)
	if !ok {
		return
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		*probs = append(*probs, key+": "+strconv.Quote(v)+" is not a boolean")
		return
	}
	*dst = b
}

func overrideInt(dst *int, key string, lookup Lookup, probs *[]string) {
	v, ok := nonempty(lookup, key)
	if !ok {
		return
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		*probs = append(*probs, key+": "+strconv.Quote(v)+" is not an integer")
		return
	}
	*dst = n
}

func nonempty(lookup Lookup, key string) (string, bool) {
	if lookup == nil {
		return "", false
	}
	v, ok := lookup(key)
	if !ok {
		return "", false
	}
	v = strings.TrimSpace(v)
	if v == "" {
		return "", false
	}
	return v, true
}

// shareKeys keeps the old "one DeepSeek key covers both" behavior, but only
// when the two features selected the same provider. Copying a DeepSeek key
// onto an OpenAI endpoint would just fail at request time.
func shareKeys(s *Settings) {
	if s.AI.Provider == provider.ProviderNone || s.ASR.Provider == provider.ProviderNone {
		return
	}
	if s.AI.Provider != s.ASR.Provider {
		return
	}
	switch {
	case s.AI.APIKey == "" && s.ASR.APIKey != "":
		s.AI.APIKey = s.ASR.APIKey
		s.Notes = append(s.Notes, Note{Text: fmt.Sprintf("ai: no api key of its own; using the asr key because both providers are %s", s.AI.Provider)})
	case s.ASR.APIKey == "" && s.AI.APIKey != "":
		s.ASR.APIKey = s.AI.APIKey
		s.Notes = append(s.Notes, Note{Text: fmt.Sprintf("asr: no api key of its own; using the ai key because both providers are %s", s.ASR.Provider)})
	}
}

func noteMissingKeyEnv(s *Settings, bits keyEnv) {
	if bits.aiUnset && bits.aiName != "" && s.AI.APIKey == "" && s.AI.Provider != provider.ProviderNone {
		s.Notes = append(s.Notes, Note{Warn: true, Text: "ai.api_key_env: " + bits.aiName + " is unset"})
	}
	if bits.asrUnset && bits.asrName != "" && s.ASR.APIKey == "" && s.ASR.Provider != provider.ProviderNone {
		s.Notes = append(s.Notes, Note{Warn: true, Text: "asr.api_key_env: " + bits.asrName + " is unset"})
	}
	if bits.tgUnset && bits.tgName != "" && s.Telegram.Token == "" {
		s.Notes = append(s.Notes, Note{Warn: true, Text: "telegram.token_env: " + bits.tgName + " is unset"})
	}
}

func prefixProblems(field string, err error) []string {
	var list []string
	var probs provider.Problems
	if errors.As(err, &probs) {
		list = probs
	} else {
		list = []string{err.Error()}
	}
	out := make([]string, len(list))
	for i, item := range list {
		out[i] = field + "." + item
	}
	return out
}

func expandField(label, value string, lookup Lookup, probs *[]string) string {
	out, err := expand(value, lookup)
	if err != nil {
		*probs = append(*probs, label+": "+err.Error())
	}
	return strings.TrimSpace(out)
}
