package eventlog

// Fifth E3 core security review (2026-11-28): credential shapes and
// contexts not tried by rounds 1 to 4, against the event/log redactor
// (INV-6). Pattern-based redaction is never complete; a FINDING here is a
// common shape that passes in clear.

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
	"testing"
)

func TestE3R5_Redact_ContextsAndShapes(t *testing.T) {
	b := make([]byte, 20)
	_, _ = rand.Read(b)
	rnd := hex.EncodeToString(b) // 40 hex chars
	type c struct{ line, secret string }
	cases := map[string]c{
		// Tool output stored as a JSON string inside JSON (escaped quotes):
		// the most common way a config file or HTTP body reaches an event.
		"password in escaped JSON":      {`{\"password\":\"` + rnd[:20] + `\"}`, rnd[:20]},
		"authorization in escaped JSON": {`{\"Authorization\":\"Bearer ` + rnd + `\"}`, rnd},
		"api_key in escaped JSON":       {`{\"api_key\":\"` + rnd[:24] + `\"}`, rnd[:24]},
		// HTTP and CLI shapes.
		"Cookie header (curl -v)":            {"> Cookie: session=" + rnd + "; theme=dark", rnd},
		"Set-Cookie header":                  {"< Set-Cookie: sid=" + rnd + "; HttpOnly", rnd},
		"Redis URL with empty user":          {"REDIS_URL=redis://:" + rnd[:20] + "@cache:6379/0", rnd[:20]},
		".netrc line":                        {"machine api.example.com login bot password " + rnd[:20], rnd[:20]},
		"--password flag with a space":       {"mysql --user root --password " + rnd[:20] + " db", rnd[:20]},
		"curl -u user:password":              {"curl -u admin:" + rnd[:20] + " https://x", rnd[:20]},
		"Slack app-level token (xapp-)":      {"xapp-1-A0" + strings.ToUpper(rnd[:9]) + "-1234567890123-" + rnd, rnd},
		"URL-encoded JSON password":          {"body=%7B%22password%22%3A%22" + rnd[:20] + "%22%7D", rnd[:20]},
		"PEM key with escaped newlines":      {`"key":"-----BEGIN PRIVATE KEY-----\nMIIE` + rnd + `\n-----END PRIVATE KEY-----"`, rnd},
		"Bearer token in a query string":     {"GET /x?access_token=" + rnd + "&y=1", rnd},
		"Basic auth header value base64":     {"Authorization: Basic YWRtaW46" + rnd[:16], "YWRtaW46" + rnd[:16]},
		"GitHub App installation token":      {"token ghs_" + strings.Repeat("aB3x", 9), "ghs_" + strings.Repeat("aB3x", 9)},
		"Anthropic admin key (sk-ant-admin)": {"sk-ant-admin01-" + rnd + rnd[:8], rnd},
	}
	var missed []string
	for name, cs := range cases {
		if strings.Contains(Redact("tool output: "+cs.line+" end"), cs.secret) {
			missed = append(missed, name)
		}
	}
	if len(missed) > 0 {
		t.Errorf("FINDING (Low): these credentials pass the event/log redactor in clear (%d of %d): %s",
			len(missed), len(cases), strings.Join(missed, "; "))
	}
}
