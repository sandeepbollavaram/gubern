package eventlog

// Fourth E3 core security review (2026-11-27): credential shapes not tried
// by rounds 1 to 3, against the event/log redactor (INV-6). Pattern-based
// redaction is never complete; a FINDING here is a common shape that passes
// in clear.

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
	"testing"
)

func TestE3R4_Redact_MoreCommonShapes(t *testing.T) {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	rnd := hex.EncodeToString(b) // 48 hex chars
	alnum := strings.Repeat("aB3x", 12)
	cases := map[string]string{
		"Authorization header as JSON (fetch/axios logs)": `{"Authorization":"Bearer ` + rnd + `"}`,
		"Authorization header as Go/Python dict":          `'Authorization': 'Bearer ` + rnd + `'`,
		"AWS temporary access key id (ASIA)":              "ASIA" + strings.ToUpper(rnd[:16]),
		"Google OAuth access token (ya29.)":               "ya29.a0" + alnum + "_" + alnum,
		"Google OAuth client secret (GOCSPX-)":            "GOCSPX-" + alnum[:28],
		"Groq key (gsk_)":                                 "gsk_" + alnum + "ab",
		"xAI key (xai-)":                                  "xai-" + alnum + alnum[:32],
		"Shopify access token (shpat_)":                   "shpat_" + rnd[:32],
		"PyPI upload token (pypi-)":                       "pypi-AgEIcHlwaS5vcmc" + alnum + alnum,
		"Tailscale auth key (tskey-)":                     "tskey-auth-k" + alnum[:10] + "CNTRL-" + alnum[:30],
		"Mailgun key (key-)":                              "key-" + rnd[:32],
		"Twilio API key SID (SK...)":                      "SK" + rnd[:32],
	}
	var missed []string
	for name, secret := range cases {
		line := "tool output: " + secret + " end"
		if strings.Contains(Redact(line), secret) {
			missed = append(missed, name)
		}
	}
	if len(missed) > 0 {
		t.Errorf("FINDING (Low): these credential shapes pass the event/log redactor in clear (%d of %d): %s",
			len(missed), len(cases), strings.Join(missed, "; "))
	}
}

// Confirm: the shapes that the fixes of rounds 1 to 3 added still redact
// when they appear inside JSON, quotes or a URL query (round 4 tries the
// fixes in other contexts).
func TestE3R4_Redact_FixedShapesInOtherContexts(t *testing.T) {
	b := make([]byte, 20)
	_, _ = rand.Read(b)
	rnd := hex.EncodeToString(b)
	cases := map[string]string{
		"Stripe in JSON":        `{"key":"sk_live_` + rnd[:24] + `"}`,
		"GitHub PAT in quotes":  `"ghp_` + strings.Repeat("aB3", 12) + `"`,
		"token= query":          "https://api.example.com/x?token=" + rnd + "&a=1",
		"password in JSON":      `{"password": "` + rnd[:16] + `"}`,
		"Telegram bot in a URL": "https://api.telegram.org/bot123456789:" + strings.Repeat("aB3_x", 7) + "/getMe",
	}
	for name, secret := range cases {
		out := Redact("x " + secret + " y")
		var sensitive string
		switch name {
		case "Stripe in JSON":
			sensitive = "sk_live_" + rnd[:24]
		case "GitHub PAT in quotes":
			sensitive = "ghp_" + strings.Repeat("aB3", 12)
		case "token= query":
			sensitive = rnd
		case "password in JSON":
			sensitive = rnd[:16]
		case "Telegram bot in a URL":
			sensitive = strings.Repeat("aB3_x", 7)
		}
		if strings.Contains(out, sensitive) {
			t.Errorf("FINDING (Low): %s passes in clear: %s", name, out)
		}
	}
}
