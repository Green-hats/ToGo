// Package server is the ToGo cloud: a small Go service that the desktop app
// signs in to, syncs its tasks and memories with, and asks to turn speech and
// text into tasks.
//
// Everything is plain net/http and database/sql so that it deploys as one
// static binary with one SQLite file beside it:
//
//	togo-server -config /etc/togo/togo.yaml
//
// With no config file, the same settings still come from flags and the
// environment.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"togo/server/internal/asr"
	"togo/server/internal/auth"
	"togo/server/store"
	"togo/shared"
)

// Version is the server's version, reported by the health check.
const Version = "0.1.0"

// Config holds what the server needs.
type Config struct {
	// Store persists accounts, tasks and memories.
	Store *store.Store
	// AI parses text into tasks. Nil leaves the analyzer unavailable.
	AI Analyzer
	// ASR transcribes recordings. Nil leaves voice input unavailable.
	ASR Transcriber
	// Secret signs short-lived audio URLs. Required.
	Secret string
	// AllowSignup lets anyone create an account. When false, only a request
	// carrying the signup token, or the very first account, may register.
	AllowSignup bool
	// SignupToken is what AllowSignup's closed mode asks for.
	SignupToken string
	// MaxPull caps how many rows a pull returns per collection.
	MaxPull int
	// MaxAnalyzePerDay and MaxTranscribePerDay cap each account's daily use of
	// the paid upstreams. Zero means the defaults below.
	MaxAnalyzePerDay    int
	MaxTranscribePerDay int
	// Logger receives the server's log; nil uses slog's default.
	Logger *slog.Logger
	// Now returns the current time, which tests fix.
	Now func() time.Time
	// TelegramToken is the bot token. Empty leaves linking unavailable.
	TelegramToken string
	// BotUsername returns the bot's username without "@", for the deep link.
	// Nil means the link response has a code and no URL until the poller has
	// cached the name.
	BotUsername func(ctx context.Context) (string, error)
}

// Analyzer turns text into tasks.
type Analyzer interface {
	Analyze(ctx context.Context, req shared.AnalyzeRequest) (shared.AnalyzeResult, error)
	Name() string
}

// Transcriber turns a WAV recording into text.
type Transcriber interface {
	Transcribe(ctx context.Context, wav []byte, language string) (asr.Result, error)
	Name() string
}

// Server is the HTTP handler.
type Server struct {
	cfg    Config
	log    *slog.Logger
	mux    *http.ServeMux
	limits limits
}

// limits carries the daily caps with defaults applied.
type limits struct{ analyze, transcribe int }

// New returns a server for the config.
func New(cfg Config) *Server {
	if cfg.MaxPull <= 0 {
		cfg.MaxPull = 500
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	l := limits{analyze: cfg.MaxAnalyzePerDay, transcribe: cfg.MaxTranscribePerDay}
	if l.analyze <= 0 {
		l.analyze = 200
	}
	if l.transcribe <= 0 {
		l.transcribe = 200
	}
	s := &Server{cfg: cfg, log: cfg.Logger, limits: l, mux: http.NewServeMux()}
	s.routes()
	return s
}

// ServeHTTP routes the request, adds the common headers and recovers a panic
// into a 500.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if v := recover(); v != nil {
			s.log.Error("panic serving request", "path", r.URL.Path, "panic", v)
			writeError(w, http.StatusInternalServerError, shared.ErrCodeInternal, "服务器内部错误。")
		}
	}()
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	s.mux.ServeHTTP(w, r)
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealth)

	s.mux.HandleFunc("POST /api/v1/auth/register", s.handleRegister)
	s.mux.HandleFunc("POST /api/v1/auth/login", s.handleLogin)
	s.mux.HandleFunc("POST /api/v1/auth/logout", s.auth(s.handleLogout))
	s.mux.HandleFunc("GET /api/v1/me", s.auth(s.handleMe))

	s.mux.HandleFunc("POST /api/v1/sync/push", s.auth(s.handlePush))
	s.mux.HandleFunc("POST /api/v1/sync/pull", s.auth(s.handlePull))

	s.mux.HandleFunc("POST /api/v1/ai/analyze", s.auth(s.handleAnalyze))
	s.mux.HandleFunc("POST /api/v1/asr/transcribe", s.auth(s.handleTranscribe))

	s.mux.HandleFunc("POST /api/v1/telegram/link", s.auth(s.handleTelegramConnect))
	s.mux.HandleFunc("GET /api/v1/telegram/link", s.auth(s.handleTelegramStatus))
	s.mux.HandleFunc("DELETE /api/v1/telegram/link", s.auth(s.handleTelegramDisconnect))
}

// user is what the auth middleware puts in the request's context.
type userKey struct{}

// authedUser returns the caller, which the auth middleware stored.
func authedUser(r *http.Request) store.User {
	u, _ := r.Context().Value(userKey{}).(store.User)
	return u
}

// auth wraps a handler so that it runs only for a request with a valid bearer
// token, whose user it puts in the context.
func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := bearerToken(r)
		if token == "" {
			writeError(w, http.StatusUnauthorized, shared.ErrCodeUnauthorized, "请重新登录。")
			return
		}
		user, err := s.cfg.Store.TokenUser(r.Context(), hashToken(token))
		if err != nil {
			writeError(w, http.StatusUnauthorized, shared.ErrCodeUnauthorized, "登录已过期，请重新登录。")
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), userKey{}, user)))
	}
}

// bearerToken reads the token from the Authorization header.
func bearerToken(r *http.Request) string {
	header := r.Header.Get("Authorization")
	if header == "" {
		return ""
	}
	scheme, token, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

// hashToken is the digest a token is stored under. Tokens are random 32-byte
// values, so a SHA-256 digest is enough; the database never holds one that
// could be replayed.
func hashToken(token string) string { return auth.TokenDigest(token) }

// ---- JSON helpers ----

const maxBody = 8 << 20 // 8 MiB, which also bounds an audio upload

func readJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if v == nil {
		return
	}
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Default().Error("write response", "err", err)
	}
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, shared.ErrorResponse{Code: code, Message: message})
}

// errUnsupported is what a nil upstream reports.
var errUnsupported = errors.New("server: the feature is not configured")
