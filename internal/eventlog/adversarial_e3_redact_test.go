package eventlog

// E3 core security review (2026-11-27): the event/log redactor against
// common credential formats. Redaction is pattern-based (never a claim of
// completeness); a FINDING here is a common format that reaches the event
// log, the SSE stream and run checkpoints in clear.

import (
	"strings"
	"testing"
)

func TestE3_Redact_CommonCredentialFormats(t *testing.T) {
	// Synthetic values in each vendor's documented shape (not real keys).
	cases := map[string]string{
		"Stripe live secret key":      "sk_live_" + strings.Repeat("a1B2", 6),
		"Stripe restricted key":       "rk_live_" + strings.Repeat("a1B2", 6),
		"Hugging Face token":          "hf_" + strings.Repeat("aB3d", 9),
		"npm token":                   "npm_" + strings.Repeat("aB3d", 9),
		"Slack webhook URL":           "https://hooks.slack.com/services/T00000000/B00000000/" + strings.Repeat("X", 24),
		"Discord bot token":           "MTA" + strings.Repeat("x", 21) + "." + strings.Repeat("y", 6) + "." + strings.Repeat("z", 27),
		"Azure storage conn string":   "DefaultEndpointsProtocol=https;AccountName=acct;AccountKey=" + strings.Repeat("Q", 86) + "==;EndpointSuffix=core.windows.net",
		"OpenAI key (control)":        "sk-proj-" + strings.Repeat("a", 30),
		"password= (control)":         "password=hunter2hunter2",
		"Gubern API key (control)":    strings.Repeat("a", 16) + "." + strings.Repeat("b", 64),
		"Anthropic key (control)":     "sk-ant-" + strings.Repeat("a", 30),
		"PEM key (control)":           "-----BEGIN PRIVATE KEY-----\nMIIB\n-----END PRIVATE KEY-----",
		"Bearer header (control)":     "Authorization: Bearer abcdefghijklmnop",
		"URL credentials (control)":   "postgres://app:s3cr3tpass@db:5432/x",
		"GitHub token (control)":      "ghp_" + strings.Repeat("A", 36),
		"AWS access key id (control)": "AKIA" + strings.Repeat("A", 16),
	}
	var missed []string
	for name, secret := range cases {
		line := "tool output: " + secret + " end"
		if strings.Contains(Redact(line), secret) {
			missed = append(missed, name)
		}
	}
	for _, m := range missed {
		if strings.Contains(m, "(control)") {
			t.Errorf("control case not redacted: %s", m)
		}
	}
	var findings []string
	for _, m := range missed {
		if !strings.Contains(m, "(control)") {
			findings = append(findings, m)
		}
	}
	if len(findings) > 0 {
		t.Errorf("FINDING (Low): these credential formats pass the event/log redactor in clear: %s", strings.Join(findings, ", "))
	}
}
