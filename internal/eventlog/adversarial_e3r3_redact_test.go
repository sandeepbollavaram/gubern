package eventlog

// Third E3 core security review (2026-11-27): credential shapes not tried
// by rounds 1 and 2, against the event/log redactor (INV-6). Pattern-based
// redaction is never complete; a FINDING here is a common shape that passes
// in clear.

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/auth"
)

func TestE3R3_Redact_GubernKeyAndOtherShapes(t *testing.T) {
	// Gubern's own API key, exactly as the key store issues it.
	keys := auth.NewAPIKeyStore()
	_, gubernKey, err := keys.Issue("p", "default", nil, "e3r3", 0)
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 20)
	_, _ = rand.Read(b)
	rnd := hex.EncodeToString(b)
	cases := map[string]string{
		"Gubern API key, bare (as printed by a command)": gubernKey,
		"Gubern API key in an env line":                  "GUBERN_API_KEY=" + gubernKey,
		"URL with a password":                            "https://deploy:S3cretPassw0rd" + rnd[:6] + "@git.example.com/repo.git",
		"Postgres DSN with a password":                   "postgres://app:Pg" + rnd[:12] + "@db.internal:5432/app",
		"Azure SAS signature":                            "https://acct.blob.core.windows.net/c?sv=2022-11-02&sig=" + strings.Repeat("Ab3", 14) + "%3D",
		"PKCS#8 private key":                             "-----BEGIN " + "PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASC\n-----END PRIVATE KEY-----",
		"EC private key":                                 "-----BEGIN EC " + "PRIVATE KEY-----\nMHcCAQEEIBkg4LVWM9nuwNSk3yByxZpYRTBnVJk5\n-----END EC PRIVATE KEY-----",
		"DigitalOcean token":                             "dop_v1_" + rnd + rnd[:24],
		"Linear API key":                                 "lin_api_" + strings.Repeat("aB3", 13) + "x",
		"Supabase access token":                          "sbp_" + rnd,
		"Anthropic key":                                  "sk-ant-api03-" + strings.Repeat("aB3-", 23) + "AA",
		"OpenAI project key":                             "sk-proj-" + strings.Repeat("aB3_", 30),
		"bearer token lower case":                        "authorization: bearer " + rnd + rnd,
	}
	var missed []string
	for name, secret := range cases {
		line := "tool output: " + secret + " end"
		if strings.Contains(Redact(line), secret) {
			missed = append(missed, name)
		}
	}
	if len(missed) > 0 {
		t.Errorf("FINDING (Low): these credential shapes pass the event/log redactor in clear: %s", strings.Join(missed, "; "))
	}
}
