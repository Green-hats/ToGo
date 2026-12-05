package config

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// substPattern matches ${NAME} and ${NAME:-default}. The default is literal
// text, not a nested substitution: nesting would hide which variable was
// actually unset.
var substPattern = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(:-([^}]*))?\}`)

// expand replaces ${VAR} and ${VAR:-default} in s.
//
// ${VAR} is an error when VAR is unset, so a typo in a variable name fails
// at startup instead of becoming an empty API key. ${VAR:-default} uses the
// default when VAR is unset or blank, and the default may itself be empty.
// A variable that is set, even to spaces, is used as-is for ${VAR}; the
// caller trims the whole field afterwards.
func expand(s string, lookup Lookup) (string, error) {
	if lookup == nil {
		lookup = func(string) (string, bool) { return "", false }
	}
	if !strings.Contains(s, "${") {
		return s, nil
	}

	matches := substPattern.FindAllStringSubmatchIndex(s, -1)
	var b strings.Builder
	var probs []string
	malformed := false
	cursor := 0
	for _, m := range matches {
		if strings.Contains(s[cursor:m[0]], "${") {
			malformed = true
		}
		b.WriteString(s[cursor:m[0]])

		name := s[m[2]:m[3]]
		hasDefault := m[4] >= 0
		var def string
		if hasDefault && m[6] >= 0 {
			def = s[m[6]:m[7]]
		}
		if strings.Contains(def, "$") {
			probs = append(probs, fmt.Sprintf("${%s:...}: nested expansion is not supported", name))
			cursor = m[1]
			continue
		}

		val, ok := lookup(name)
		switch {
		case hasDefault && (!ok || strings.TrimSpace(val) == ""):
			b.WriteString(def)
		case !ok:
			probs = append(probs, fmt.Sprintf("environment variable %s is not set (write ${%s:-} to allow it to be empty)", name, name))
		default:
			b.WriteString(val)
		}
		cursor = m[1]
	}
	if strings.Contains(s[cursor:], "${") {
		malformed = true
	}
	b.WriteString(s[cursor:])
	if malformed {
		probs = append(probs, "malformed ${...} substitution")
	}
	if len(probs) > 0 {
		return b.String(), errors.New(strings.Join(probs, "; "))
	}
	return b.String(), nil
}
