// Command togo-server is the ToGo cloud: accounts, sync, AI analysis and
// speech recognition behind one small binary.
//
//	togo-server -addr :8080 -db ./togo.db
//
// The environment, or the flags of the same names, configure the upstreams:
//
//	TOGO_AI_BASE_URL     https://api.deepseek.com   (any OpenAI-compatible API)
//	TOGO_AI_API_KEY      the key for that endpoint
//	TOGO_AI_MODEL        deepseek-flash
//	TOGO_ASR_BASE_URL    https://api.deepseek.com   (DeepSeek ASR, or OpenAI-compatible)
//	TOGO_ASR_API_KEY     the key for that endpoint
//	TOGO_ASR_MODEL       whisper-1, for an OpenAI-compatible endpoint only
//	TOGO_ASR_PROTOCOL    deepseek (the default) or openai
//
// With no AI endpoint the server still parses text, with its rule-based
// fallback; with no ASR endpoint the app's voice button reports that the
// server cannot transcribe.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"togo/parser"
	"togo/server/internal/asr"
	"togo/server/internal/auth"
	"togo/server/internal/server"
	"togo/server/store"
)

func main() {
	var (
		addr        = flag.String("addr", env("TOGO_ADDR", ":8080"), "address to listen on")
		dbPath      = flag.String("db", env("TOGO_DB", "togo.db"), "path of the SQLite database")
		secret      = flag.String("secret", env("TOGO_SECRET", ""), "secret that signs tokens; generated when empty")
		allowSignup = flag.Bool("open-signup", envBool("TOGO_OPEN_SIGNUP", false), "let anyone create an account")
		signupToken = flag.String("signup-token", env("TOGO_SIGNUP_TOKEN", ""), "token a registration must carry")
		aiBase      = flag.String("ai-base-url", env("TOGO_AI_BASE_URL", "https://api.deepseek.com"), "OpenAI-compatible API root for the analyzer")
		aiKey       = flag.String("ai-key", env("TOGO_AI_API_KEY", ""), "key for the analyzer")
		aiModel     = flag.String("ai-model", env("TOGO_AI_MODEL", "deepseek-flash"), "model for the analyzer")
		asrBase     = flag.String("asr-base-url", env("TOGO_ASR_BASE_URL", "https://api.deepseek.com"), "speech-to-text API root")
		asrKey      = flag.String("asr-key", env("TOGO_ASR_API_KEY", ""), "key for the speech-to-text API")
		asrModel    = flag.String("asr-model", env("TOGO_ASR_MODEL", ""), "transcription model, for an OpenAI-compatible endpoint")
		asrProtocol = flag.String("asr-protocol", env("TOGO_ASR_PROTOCOL", "deepseek"), "deepseek or openai")
		aiPerDay    = flag.Int("ai-per-day", envInt("TOGO_AI_PER_DAY", 200), "AI analyses one account may make a day")
		asrPerDay   = flag.Int("asr-per-day", envInt("TOGO_ASR_PER_DAY", 200), "transcriptions one account may make a day")
	)
	flag.Parse()

	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(log)

	db, err := store.Open(*dbPath)
	if err != nil {
		log.Error("open the database", "path", *dbPath, "err", err)
		os.Exit(1)
	}
	defer db.Close()

	if *secret == "" {
		// A secret that changes on every restart would invalidate sessions;
		// keep the generated one in the database's directory.
		*secret = env("TOGO_SECRET", "")
	}
	if *secret == "" {
		*secret = auth.NewID(32)
		log.Warn("no TOGO_SECRET set: generating one for this run, so tokens do not survive a restart")
	}

	// The AI key falls back to the ASR key and the other way around: a
	// deployment usually has one DeepSeek key for both.
	if *aiKey == "" {
		*aiKey = *asrKey
	}
	if *asrKey == "" {
		*asrKey = *aiKey
	}

	cfg := server.Config{
		Store:               db,
		Secret:              *secret,
		AllowSignup:         *allowSignup,
		SignupToken:         *signupToken,
		MaxAnalyzePerDay:    *aiPerDay,
		MaxTranscribePerDay: *asrPerDay,
		Logger:              log,
	}
	// Without a key the analyzer still answers, with the rule-based parser,
	// which gives the app something useful before a key is set up.
	if strings.TrimSpace(*aiBase) != "" && *aiKey != "" {
		cfg.AI = parser.New(parser.Config{BaseURL: *aiBase, APIKey: *aiKey, Model: *aiModel})
		log.Info("analyzer", "model", *aiModel, "endpoint", *aiBase)
	} else {
		cfg.AI = parser.NewFallback(time.Local)
		log.Warn("no AI key: text is parsed with the rule-based fallback, not a model")
	}
	if *asrKey != "" {
		cfg.ASR = asr.New(asr.Config{
			BaseURL: *asrBase, APIKey: *asrKey, Model: *asrModel, Protocol: *asrProtocol,
		})
	}

	if cfg.ASR == nil {
		log.Warn("no ASR key: voice input will be unavailable")
	} else {
		log.Info("transcriber", "endpoint", *asrBase, "protocol", *asrProtocol, "model", *asrModel)
	}

	srv := &http.Server{
		Addr:              *addr,
		Handler:           server.New(cfg),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		log.Info("listening", "addr", *addr, "db", *dbPath)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("serve", "err", err)
			stop()
		}
	}()

	<-ctx.Done()
	log.Info("shutting down")
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil {
		log.Error("shutdown", "err", err)
	}
}

func env(name, fallback string) string {
	if v, ok := os.LookupEnv(name); ok && strings.TrimSpace(v) != "" {
		return v
	}
	return fallback
}

func envBool(name string, fallback bool) bool {
	v, ok := os.LookupEnv(name)
	if !ok {
		return fallback
	}
	b, err := strconv.ParseBool(strings.TrimSpace(v))
	if err != nil {
		return fallback
	}
	return b
}

func envInt(name string, fallback int) int {
	v, ok := os.LookupEnv(name)
	if !ok {
		return fallback
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return fallback
	}
	return n
}
