package config

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
)

// Invocation is the result of parsing the server's command line.
type Invocation struct {
	// ConfigPath is the -config value. ConfigSet is true when the flag was
	// present. An empty -config is an error, so a set path is never blank.
	ConfigPath string
	ConfigSet  bool
	Flags      Overrides
}

// ParseArgs parses the server's flags. -h returns flag.ErrHelp after the
// usage has been written to stderr. Unknown flags and unexpected arguments
// are errors. Flags that were not passed stay nil in Flags, so Load can tell
// them from flags that were passed as empty.
func ParseArgs(args []string) (Invocation, error) {
	return parseArgs(args, nil)
}

func parseArgs(args []string, output io.Writer) (Invocation, error) {
	fs := flag.NewFlagSet("togo-server", flag.ContinueOnError)
	if output == nil {
		output = fs.Output()
	}
	fs.SetOutput(output)

	configPath := fs.String("config", "", "YAML config file (default: ./togo.yaml if it exists, otherwise ./config.yaml)")
	addr := fs.String("addr", "", "address to listen on (overrides listen)")
	dbPath := fs.String("db", "", "path of the SQLite database (overrides db)")
	secret := fs.String("secret", "", "secret that signs tokens; generated when empty")
	openSignup := fs.Bool("open-signup", false, "let anyone create an account")
	signupToken := fs.String("signup-token", "", "token a registration must carry")
	aiProvider := fs.String("ai-provider", "", "analyzer provider: deepseek, openai, or none")
	aiBase := fs.String("ai-base-url", "", "API root for the analyzer")
	aiKey := fs.String("ai-key", "", "key for the analyzer")
	aiModel := fs.String("ai-model", "", "model for the analyzer")
	aiPerDay := fs.Int("ai-per-day", 0, "AI analyses one account may make a day")
	asrProvider := fs.String("asr-provider", "", "speech provider: deepseek, openai, or none")
	asrBase := fs.String("asr-base-url", "", "speech-to-text API root")
	asrKey := fs.String("asr-key", "", "key for the speech-to-text API")
	asrModel := fs.String("asr-model", "", "transcription model, for an OpenAI-compatible endpoint")
	asrProtocol := fs.String("asr-protocol", "", "deprecated name of -asr-provider: deepseek or openai")
	asrPerDay := fs.Int("asr-per-day", 0, "transcriptions one account may make a day")
	telegramToken := fs.String("telegram-token", "", "Telegram bot token (overrides telegram.token)")

	if err := fs.Parse(args); err != nil {
		return Invocation{}, err
	}
	if fs.NArg() > 0 {
		return Invocation{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if strings.TrimSpace(*configPath) == "" && wasSet(fs, "config") {
		return Invocation{}, errors.New("-config requires a file path")
	}

	set := visited(fs)

	inv := Invocation{ConfigPath: strings.TrimSpace(*configPath), ConfigSet: set["config"]}
	if set["addr"] {
		inv.Flags.Listen = addr
	}
	if set["db"] {
		inv.Flags.DB = dbPath
	}
	if set["secret"] {
		inv.Flags.Secret = secret
	}
	if set["open-signup"] {
		inv.Flags.OpenSignup = openSignup
	}
	if set["signup-token"] {
		inv.Flags.SignupToken = signupToken
	}
	if set["ai-provider"] {
		inv.Flags.AIProvider = aiProvider
	}
	if set["ai-base-url"] {
		inv.Flags.AIBaseURL = aiBase
	}
	if set["ai-key"] {
		inv.Flags.AIKey = aiKey
	}
	if set["ai-model"] {
		inv.Flags.AIModel = aiModel
	}
	if set["ai-per-day"] {
		inv.Flags.AIPerDay = aiPerDay
	}
	// -asr-provider is the name that matches the config file. -asr-protocol
	// remains so existing scripts keep working, and loses when both are set.
	switch {
	case set["asr-provider"]:
		inv.Flags.ASRProvider = asrProvider
	case set["asr-protocol"]:
		inv.Flags.ASRProvider = asrProtocol
	}
	if set["asr-base-url"] {
		inv.Flags.ASRBaseURL = asrBase
	}
	if set["asr-key"] {
		inv.Flags.ASRKey = asrKey
	}
	if set["asr-model"] {
		inv.Flags.ASRModel = asrModel
	}
	if set["asr-per-day"] {
		inv.Flags.ASRPerDay = asrPerDay
	}
	if set["telegram-token"] {
		inv.Flags.TelegramToken = telegramToken
	}
	return inv, nil
}

func visited(fs *flag.FlagSet) map[string]bool {
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	return set
}

func wasSet(fs *flag.FlagSet, name string) bool {
	return visited(fs)[name]
}
