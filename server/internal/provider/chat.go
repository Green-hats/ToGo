package provider

import (
	"fmt"
	"math"
	"sort"
	"strconv"

	"togo/parser"
)

// chatBuilder is the OpenAI-compatible chat client, with one provider's
// defaults filled in. DeepSeek and the generic OpenAI provider share it:
// they speak the same /chat/completions protocol, and only the default URL
// and model differ. A provider that does not speak that protocol registers
// its own builder instead of reusing this one.
func chatBuilder(baseURL, model string) AIBuilder {
	return AIBuilder{
		DefaultBaseURL: baseURL,
		DefaultModel:   model,
		Validate:       validateChat,
		New: func(ep Endpoint) (Analyzer, error) {
			temperature, _ := asFloat(ep.Options["temperature"])
			maxTokens, _ := asInt(ep.Options["max_tokens"])
			return parser.New(parser.Config{
				BaseURL:     ep.BaseURL,
				APIKey:      ep.APIKey,
				Model:       ep.Model,
				Timeout:     ep.Timeout,
				Temperature: temperature,
				MaxTokens:   maxTokens,
			}), nil
		},
	}
}

// chatOptions are the knobs the shared chat client understands.
var chatOptions = map[string]struct{}{
	"temperature": {},
	"max_tokens":  {},
}

func validateChat(ep Endpoint) error {
	var probs Problems
	var unknown []string
	for key := range ep.Options {
		if _, ok := chatOptions[key]; !ok {
			unknown = append(unknown, key)
		}
	}
	sort.Strings(unknown)
	for _, key := range unknown {
		probs = append(probs, fmt.Sprintf("options.%s: unknown option", key))
	}
	if raw, ok := ep.Options["temperature"]; ok {
		n, good := asFloat(raw)
		switch {
		case !good:
			probs = append(probs, "options.temperature: must be a number")
		case math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || n > 2:
			// The chat client treats 0 as "use the default" (0.2). That is
			// the client's rule; the range check still accepts 0.
			probs = append(probs, "options.temperature: must be between 0 and 2")
		}
	}
	if raw, ok := ep.Options["max_tokens"]; ok {
		n, good := asInt(raw)
		if !good || n <= 0 {
			probs = append(probs, "options.max_tokens: must be a positive whole number")
		}
	}
	if len(probs) == 0 {
		return nil
	}
	return probs
}

func asFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case uint64:
		return float64(n), true
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case string:
		f, err := strconv.ParseFloat(n, 64)
		return f, err == nil
	default:
		return 0, false
	}
}

func asInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		if n > math.MaxInt || n < math.MinInt {
			return 0, false
		}
		return int(n), true
	case uint64:
		if n > uint64(math.MaxInt) {
			return 0, false
		}
		return int(n), true
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || n != math.Trunc(n) {
			return 0, false
		}
		if n > float64(math.MaxInt) || n < float64(math.MinInt) {
			return 0, false
		}
		return int(n), true
	case string:
		i, err := strconv.Atoi(n)
		return i, err == nil
	default:
		return 0, false
	}
}
