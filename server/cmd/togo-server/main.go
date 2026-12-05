// Command togo-server is the ToGo cloud: accounts, sync, AI analysis and
// speech recognition behind one small binary.
//
//	togo-server -config /etc/togo/togo.yaml
//
// Settings live in that YAML file. -config chooses it; without the flag the
// working directory's togo.yaml is used, or config.yaml if only that one
// exists. When neither file exists the process starts from flags and the
// environment, as it did before the file was introduced.
//
// A flag that was actually passed wins over the environment, and a set
// TOGO_* variable wins over the file. ${VAR} inside the file reads the
// environment, so API keys need not be written down. See togo.example.yaml.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"togo/parser"
	"togo/server/internal/auth"
	"togo/server/internal/config"
	"togo/server/internal/intake"
	"togo/server/internal/provider"
	"togo/server/internal/remind"
	"togo/server/internal/server"
	"togo/server/internal/telegram"
	"togo/server/store"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(log)

	inv, err := config.ParseArgs(os.Args[1:])
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(0)
		}
		// Flag errors are already written with the usage. Repeating the
		// message puts it after that usage, where it is easier to see, and
		// covers the errors ParseArgs reports itself.
		fmt.Fprintf(os.Stderr, "%s\n", err)
		os.Exit(2)
	}

	settings, err := config.Load(config.Source{
		Path:   inv.ConfigPath,
		Lookup: os.LookupEnv,
		Flags:  inv.Flags,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s\n", err)
		os.Exit(2)
	}
	if settings.LoadedFrom != "" {
		log.Info("config", "file", settings.LoadedFrom)
	}
	for _, note := range settings.Notes {
		if note.Warn {
			log.Warn(note.Text)
			continue
		}
		log.Info(note.Text)
	}

	db, err := store.Open(settings.DB)
	if err != nil {
		log.Error("open the database", "path", settings.DB, "err", err)
		os.Exit(1)
	}
	defer db.Close()

	secret := settings.Secret
	if secret == "" {
		// A secret that changes on every restart invalidates sessions, so an
		// operator who wants tokens to survive sets one. Generating is still
		// better than refusing to boot a fresh deployment.
		secret = auth.NewID(32)
		log.Warn("no secret set: generating one for this run, so tokens do not survive a restart")
	}

	cfg := server.Config{
		Store:               db,
		Secret:              secret,
		AllowSignup:         settings.AllowSignup,
		SignupToken:         settings.SignupToken,
		MaxAnalyzePerDay:    settings.AIPerDay,
		MaxTranscribePerDay: settings.ASRPerDay,
		Logger:              log,
		TelegramToken:       settings.Telegram.Token,
	}

	analyzer, err := provider.NewAI(settings.AI)
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: ai: %s\n", err)
		os.Exit(2)
	}
	if analyzer == nil {
		cfg.AI = parser.NewFallback(time.Local)
		if settings.AI.Provider == provider.ProviderNone {
			log.Info("analyzer", "provider", provider.ProviderNone, "parser", "rule-based")
		} else {
			log.Warn("no AI key: text is parsed with the rule-based fallback, not a model")
		}
	} else {
		cfg.AI = analyzer
		log.Info("analyzer", "provider", settings.AI.Provider, "model", analyzer.Name(), "endpoint", settings.AI.BaseURL)
	}

	transcriber, err := provider.NewASR(settings.ASR)
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: asr: %s\n", err)
		os.Exit(2)
	}
	if transcriber == nil {
		if settings.ASR.Provider == provider.ProviderNone {
			log.Info("transcriber", "provider", provider.ProviderNone)
		} else {
			log.Warn("no ASR key: voice input will be unavailable")
		}
	} else {
		cfg.ASR = transcriber
		log.Info("transcriber", "provider", settings.ASR.Provider, "endpoint", settings.ASR.BaseURL, "model", settings.ASR.Model)
	}

	var tg *telegram.Client
	if settings.Telegram.Token != "" {
		tg = telegram.NewClient(settings.Telegram.Token)
		cfg.BotUsername = func(ctx context.Context) (string, error) {
			if name, _ := db.Meta(ctx, "telegram.bot"); name != "" {
				return name, nil
			}
			user, err := tg.GetMe(ctx)
			if err != nil {
				return "", err
			}
			if user.Username != "" {
				_ = db.SetMeta(ctx, "telegram.bot", user.Username)
			}
			return user.Username, nil
		}
		log.Info("telegram", "mode", "long-poll")
	} else {
		log.Info("telegram", "enabled", false)
	}

	handler := server.New(cfg)
	// The scheduler runs even without a bot: a repeating reminder still moves
	// forward so devices pull the next time. The send is skipped when nobody
	// is linked or no token is configured.
	sched := &remind.Scheduler{
		Store: db,
		Now:   time.Now,
		Every: 15 * time.Second,
		Log:   log,
	}
	if tg != nil {
		sched.Send = tg
	}

	srv := &http.Server{
		Addr:              settings.Listen,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go sched.Run(ctx)
	if tg != nil {
		bot := &telegram.Bot{
			API:   tg,
			Store: db,
			Intake: &intake.Service{
				Store:         db,
				AI:            cfg.AI,
				ASR:           cfg.ASR,
				MaxAnalyze:    settings.AIPerDay,
				MaxTranscribe: settings.ASRPerDay,
			},
			PollTimeout: settings.Telegram.PollTimeout,
			Log:         log,
		}
		go bot.Run(ctx)
	}

	go func() {
		log.Info("listening", "addr", settings.Listen, "db", settings.DB)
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
