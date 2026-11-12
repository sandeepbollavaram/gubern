package eventlog

import (
	"strings"
	"unicode/utf8"
)

// titleMax is the longest title kept, in characters.
const titleMax = 80

// RunTitle makes a short title from the message a run was started with:
// the mode command ("/agent", "/team", "research") and its flags are
// dropped, whitespace is folded, secrets are redacted, and the result is
// cut to 80 characters.
func RunTitle(message string) string {
	s := strings.TrimSpace(message)
	for _, prefix := range []string{"/agent", "/team", "/research", "research"} {
		if strings.HasPrefix(strings.ToLower(s), prefix+" ") || strings.EqualFold(s, prefix) {
			s = strings.TrimSpace(s[len(prefix):])
			break
		}
	}
	// Flags before the task: --check "make test", --workspace x, --network off.
	for strings.HasPrefix(s, "--") {
		name, rest, _ := strings.Cut(s, " ")
		rest = strings.TrimSpace(rest)
		if strings.Contains(name, "=") || rest == "" {
			s = rest
			continue
		}
		// The flag's value: quoted, or one word.
		if q := rest[0]; q == '"' || q == '\'' {
			if end := strings.IndexByte(rest[1:], q); end >= 0 {
				rest = rest[end+2:]
			}
		} else {
			_, rest, _ = strings.Cut(rest, " ")
		}
		s = strings.TrimSpace(rest)
	}
	if line, _, ok := strings.Cut(s, "\n"); ok {
		s = line
	}
	s = strings.Join(strings.Fields(Redact(s)), " ")
	if utf8.RuneCountInString(s) > titleMax {
		r := []rune(s)
		s = strings.TrimSpace(string(r[:titleMax-1])) + "…"
	}
	return s
}
