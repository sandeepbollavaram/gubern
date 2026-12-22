package eventlog

// Second E3 core security review (2026-11-27): more credential shapes, and
// spellings of the ones already covered (case, separators, JSON, quoting),
// against the event/log redactor. Pattern-based redaction is never complete;
// a FINDING here is a common shape that passes in clear.

import (
	"strings"
	"testing"
)

func TestE3R2_Redact_MoreFormatsAndSpellings(t *testing.T) {
	cases := map[string]string{
		"GitHub fine-grained PAT":        "github_pat_" + strings.Repeat("A1b2", 20),
		"GitHub OAuth token":             "gho_" + strings.Repeat("A", 36),
		"GitLab PAT":                     "glpat-" + strings.Repeat("a1B2", 5),
		"Google API key":                 "AIza" + strings.Repeat("B", 35),
		"Telegram bot token":             "123456789:" + strings.Repeat("AbC", 11) + "de",
		"SendGrid key":                   "SG." + strings.Repeat("a", 22) + "." + strings.Repeat("b", 43),
		"JWT":                            "eyJhbGciOiJIUzI1NiJ9." + "eyJzdWIiOiIxMjM0NTY3ODkwIn0." + strings.Repeat("s", 43),
		"AWS secret in JSON":             `{"aws_secret_access_key":"` + strings.Repeat("Q", 40) + `"}`,
		"api_key in JSON":                `{"api_key": "` + strings.Repeat("k", 32) + `"}`,
		"PASSWORD upper case":            "PASSWORD=hunter2hunter2",
		"password with colon":            "password: hunter2hunter2",
		"x-api-key header":               "X-API-Key: " + strings.Repeat("a", 16) + "." + strings.Repeat("b", 64),
		"Basic auth header":              "Authorization: Basic dXNlcjpodW50ZXIyaHVudGVyMg==",
		"OpenSSH private key":            "-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXk\n-----END OPENSSH PRIVATE KEY-----",
		"Gubern master key hex (64 hex)": "master key: " + strings.Repeat("0f", 32),
		"Gubern cluster secret env":      "GUBERN_CLUSTER_SECRET=" + strings.Repeat("ab", 32),
	}
	var missed []string
	for name, secret := range cases {
		line := "tool output: " + secret + " end"
		if strings.Contains(Redact(line), secret) {
			missed = append(missed, name)
		}
	}
	if len(missed) > 0 {
		t.Errorf("FINDING (Low): these credential shapes pass the event/log redactor in clear: %s", strings.Join(missed, ", "))
	}
}
