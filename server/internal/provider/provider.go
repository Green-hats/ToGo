// Package provider builds the task analyzer and the speech recognizer from a
// named provider.
//
// DeepSeek and any OpenAI-compatible endpoint are built in. A deployment
// picks one per feature in config, and the two features do not have to use
// the same provider. Another endpoint is added with Registry.RegisterAI or
// Registry.RegisterASR; the process-wide registry is the one NewAI and
// NewASR consult, also available as Default.
package provider

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"togo/server/internal/asr"
	"togo/shared"
)

const (
	// ProviderDeepSeek is DeepSeek's own API. It is the built-in default.
	ProviderDeepSeek = "deepseek"
	// ProviderOpenAI is any service that speaks the OpenAI HTTP API. The
	// base URL is what makes it "OpenAI" or a self-hosted stand-in.
	ProviderOpenAI = "openai"
	// ProviderNone turns the feature off.
	ProviderNone = "none"

	// DeepSeekBaseURL is the API root DeepSeek documents.
	DeepSeekBaseURL = "https://api.deepseek.com"
	// DeepSeekModel is the chat model used when a deployment does not name one.
	DeepSeekModel = "deepseek-flash"

	// OpenAIBaseURL is the versioned root the OpenAI paths are appended to.
	OpenAIBaseURL = "https://api.openai.com/v1"
	// OpenAIChatModel is the chat model used when a deployment does not name one.
	OpenAIChatModel = "gpt-4o-mini"
	// OpenAIASRModel is the transcription model used when a deployment does not name one.
	OpenAIASRModel = "whisper-1"
)

// Analyzer turns text into tasks. It matches the interface the HTTP server
// stores, so a value from NewAI can be installed directly.
type Analyzer interface {
	Analyze(ctx context.Context, req shared.AnalyzeRequest) (shared.AnalyzeResult, error)
	Name() string
}

// Transcriber turns a WAV recording into text.
type Transcriber interface {
	Transcribe(ctx context.Context, wav []byte, language string) (asr.Result, error)
	Name() string
}

// Endpoint is one configured upstream.
type Endpoint struct {
	// Provider is deepseek, openai, none, or a name added with Register.
	// Empty means deepseek, the historical default.
	Provider string
	// BaseURL is the API root paths are appended to. Empty uses the
	// provider's default.
	BaseURL string
	// APIKey authenticates the request. Empty leaves the feature unconfigured
	// (New returns a nil client) rather than failing: the server then parses
	// text with its rules and refuses voice input.
	APIKey string
	// Model is the model name. Empty uses the provider's default. DeepSeek's
	// speech API has no model, so its default is empty.
	Model string
	// Timeout bounds one upstream call. Zero uses the client's own default.
	Timeout time.Duration
	// Options holds provider-specific settings, such as temperature for the
	// chat providers. Unknown keys are rejected so a typo cannot pass quietly.
	Options map[string]any
}

// Problems is one or more configuration mistakes, in a stable order.
type Problems []string

func (p Problems) Error() string { return strings.Join([]string(p), "; ") }

// AIBuilder is a task-parsing provider added to a registry.
type AIBuilder struct {
	// DefaultBaseURL is used when an endpoint leaves BaseURL empty.
	DefaultBaseURL string
	// DefaultModel is used when an endpoint leaves Model empty.
	DefaultModel string
	// Validate checks options. Nil rejects every option, which is what a
	// provider with no knobs wants.
	Validate func(Endpoint) error
	// New builds the client. It is called only after Validate has passed and
	// only when the endpoint has an API key.
	New func(Endpoint) (Analyzer, error)
}

// ASRBuilder is a speech-recognition provider added to a registry.
type ASRBuilder struct {
	DefaultBaseURL string
	DefaultModel   string
	Validate       func(Endpoint) error
	New            func(Endpoint) (Transcriber, error)
}

// Registry is a set of providers. The zero value is empty; NewRegistry
// returns one that already knows DeepSeek and OpenAI.
type Registry struct {
	mu  sync.RWMutex
	ai  map[string]AIBuilder
	asr map[string]ASRBuilder
}

// defaultRegistry is what the package-level constructors use.
var defaultRegistry = NewRegistry()

// Default is the registry NewAI and NewASR use.
func Default() *Registry { return defaultRegistry }

// NewRegistry returns a registry with the built-in providers.
func NewRegistry() *Registry {
	return &Registry{
		ai: map[string]AIBuilder{
			ProviderDeepSeek: chatBuilder(DeepSeekBaseURL, DeepSeekModel),
			ProviderOpenAI:   chatBuilder(OpenAIBaseURL, OpenAIChatModel),
		},
		asr: map[string]ASRBuilder{
			ProviderDeepSeek: speechBuilder("deepseek", DeepSeekBaseURL, ""),
			ProviderOpenAI:   speechBuilder("openai", OpenAIBaseURL, OpenAIASRModel),
		},
	}
}

// RegisterAI adds a task-parsing provider. The name is matched
// case-insensitively. none is reserved, and a name already in the registry
// is rejected so a later registration cannot quietly replace a built-in.
func (r *Registry) RegisterAI(name string, b AIBuilder) error {
	name, err := registrationName(name)
	if err != nil {
		return err
	}
	if b.New == nil {
		return errors.New("provider: New is required")
	}
	if err := checkDefaultURL(b.DefaultBaseURL); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.ai[name]; ok {
		return fmt.Errorf("provider: %q is already registered", name)
	}
	r.ai[name] = b
	return nil
}

// RegisterASR adds a speech-recognition provider. See RegisterAI.
func (r *Registry) RegisterASR(name string, b ASRBuilder) error {
	name, err := registrationName(name)
	if err != nil {
		return err
	}
	if b.New == nil {
		return errors.New("provider: New is required")
	}
	if err := checkDefaultURL(b.DefaultBaseURL); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.asr[name]; ok {
		return fmt.Errorf("provider: %q is already registered", name)
	}
	r.asr[name] = b
	return nil
}

func registrationName(name string) (string, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" || name == ProviderNone {
		return "", fmt.Errorf("provider: %q cannot be registered", name)
	}
	return name, nil
}

func checkDefaultURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if err := checkURL(strings.TrimRight(raw, "/")); err != nil {
		return fmt.Errorf("provider: default base url: %w", err)
	}
	return nil
}

// NormalizeAI fills defaults and checks the endpoint. It does not require an
// API key: a deployment without one still starts, and NewAI then returns no
// client.
func (r *Registry) NormalizeAI(ep Endpoint) (Endpoint, error) {
	ep = tidy(ep)
	if ep.Provider == ProviderNone {
		return rejectNone(ep)
	}
	b, ok := r.getAI(ep.Provider)
	if !ok {
		return ep, unknownProvider(ep, r.knownAI())
	}
	return prepare(ep, b.DefaultBaseURL, b.DefaultModel, b.Validate)
}

// NormalizeASR is NormalizeAI for speech recognition.
func (r *Registry) NormalizeASR(ep Endpoint) (Endpoint, error) {
	ep = tidy(ep)
	if ep.Provider == ProviderNone {
		return rejectNone(ep)
	}
	b, ok := r.getASR(ep.Provider)
	if !ok {
		return ep, unknownProvider(ep, r.knownASR())
	}
	return prepare(ep, b.DefaultBaseURL, b.DefaultModel, b.Validate)
}

// NewAI returns the analyzer for the endpoint. A nil analyzer and a nil error
// means the feature is off: the provider is none, or no API key is set.
func (r *Registry) NewAI(ep Endpoint) (Analyzer, error) {
	ep, err := r.NormalizeAI(ep)
	if err != nil {
		return nil, err
	}
	if ep.Provider == ProviderNone || ep.APIKey == "" {
		return nil, nil
	}
	b, ok := r.getAI(ep.Provider)
	if !ok {
		return nil, Problems{fmt.Sprintf("provider: unknown %q (known: %s)", ep.Provider, r.knownAI())}
	}
	return b.New(ep)
}

// NewASR returns the transcriber for the endpoint. A nil transcriber and a
// nil error means voice input is off.
func (r *Registry) NewASR(ep Endpoint) (Transcriber, error) {
	ep, err := r.NormalizeASR(ep)
	if err != nil {
		return nil, err
	}
	if ep.Provider == ProviderNone || ep.APIKey == "" {
		return nil, nil
	}
	b, ok := r.getASR(ep.Provider)
	if !ok {
		return nil, Problems{fmt.Sprintf("provider: unknown %q (known: %s)", ep.Provider, r.knownASR())}
	}
	return b.New(ep)
}

// NewAI builds an analyzer from the default registry.
func NewAI(ep Endpoint) (Analyzer, error) { return defaultRegistry.NewAI(ep) }

// NewASR builds a transcriber from the default registry.
func NewASR(ep Endpoint) (Transcriber, error) { return defaultRegistry.NewASR(ep) }

// NormalizeAI checks an endpoint against the default registry.
func NormalizeAI(ep Endpoint) (Endpoint, error) { return defaultRegistry.NormalizeAI(ep) }

// NormalizeASR checks an endpoint against the default registry.
func NormalizeASR(ep Endpoint) (Endpoint, error) { return defaultRegistry.NormalizeASR(ep) }

func (r *Registry) getAI(name string) (AIBuilder, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	b, ok := r.ai[name]
	return b, ok
}

func (r *Registry) getASR(name string) (ASRBuilder, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	b, ok := r.asr[name]
	return b, ok
}

func (r *Registry) knownAI() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return joinNames(r.ai)
}

func (r *Registry) knownASR() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return joinNames(r.asr)
}

func joinNames[T any](m map[string]T) string {
	names := make([]string, 0, len(m)+1)
	names = append(names, ProviderNone)
	for name := range m {
		names = append(names, name)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

func tidy(ep Endpoint) Endpoint {
	ep.Provider = strings.ToLower(strings.TrimSpace(ep.Provider))
	if ep.Provider == "" {
		ep.Provider = ProviderDeepSeek
	}
	ep.APIKey = strings.TrimSpace(ep.APIKey)
	ep.Model = strings.TrimSpace(ep.Model)
	ep.BaseURL = strings.TrimSpace(ep.BaseURL)
	return ep
}

// unknownProvider reports a name the registry does not have. The base URL is
// still checked, because that mistake does not depend on which provider was
// meant. Options are named but not interpreted: their allowed keys belong to
// the provider.
func unknownProvider(ep Endpoint, known string) error {
	probs := Problems{fmt.Sprintf("provider: unknown %q (known: %s)", ep.Provider, known)}
	if ep.BaseURL != "" {
		if err := checkURL(strings.TrimRight(ep.BaseURL, "/")); err != nil {
			probs = append(probs, "base_url: "+err.Error())
		}
	}
	if len(ep.Options) > 0 {
		probs = append(probs, fmt.Sprintf("options: cannot check options for unknown provider %q", ep.Provider))
	}
	return probs
}

func rejectNone(ep Endpoint) (Endpoint, error) {
	if len(ep.Options) > 0 {
		return ep, Problems{`options: not accepted when provider is "none"`}
	}
	return ep, nil
}

func prepare(ep Endpoint, defaultURL, defaultModel string, validate func(Endpoint) error) (Endpoint, error) {
	if ep.BaseURL == "" {
		ep.BaseURL = defaultURL
	}
	ep.BaseURL = strings.TrimRight(strings.TrimSpace(ep.BaseURL), "/")
	if ep.Model == "" {
		ep.Model = defaultModel
	}
	var probs Problems
	if err := checkURL(ep.BaseURL); err != nil {
		probs = append(probs, "base_url: "+err.Error())
	}
	if validate != nil {
		if err := validate(ep); err != nil {
			probs = append(probs, asProblems(err)...)
		}
	} else if len(ep.Options) > 0 {
		probs = append(probs, unknownOptions(ep.Options)...)
	}
	if len(probs) > 0 {
		return ep, probs
	}
	return ep, nil
}

func asProblems(err error) []string {
	var probs Problems
	if errors.As(err, &probs) {
		return append([]string(nil), probs...)
	}
	return []string{err.Error()}
}

func unknownOptions(opts map[string]any) []string {
	keys := make([]string, 0, len(opts))
	for key := range opts {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]string, len(keys))
	for i, key := range keys {
		out[i] = fmt.Sprintf("options.%s: unknown option", key)
	}
	return out
}

func checkURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.Opaque != "" {
		return errors.New("must be an absolute http or https URL")
	}
	return nil
}
