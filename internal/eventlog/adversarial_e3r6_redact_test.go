package eventlog

// Sixth E3 core security review (2026-11-28): credential shapes and
// contexts not tried by rounds 1 to 5, against the event/log redactor
// (INV-6). Pattern-based redaction is never complete; a FINDING here is a
// common shape that passes in clear.

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"
)

func TestE3R6_Redact_MoreShapes(t *testing.T) {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	rnd := hex.EncodeToString(b)                // 48 hex chars
	b64 := base64.StdEncoding.EncodeToString(b) // 32 base64 chars
	type c struct{ line, secret string }
	cases := map[string]c{
		// Framework secrets named KEY (not *_secret or *_password).
		"Django SECRET_KEY":     {"SECRET_KEY=django-insecure-" + rnd[:30], rnd[:30]},
		"Rails secret_key_base": {"secret_key_base: " + rnd, rnd},
		"Laravel APP_KEY":       {"APP_KEY=base64:" + b64, b64},
		"ENCRYPTION_KEY env":    {"ENCRYPTION_KEY=" + rnd[:32], rnd[:32]},
		// Files the model reads every day.
		"PGP private key block": {"-----BEGIN PGP PRIVATE KEY BLOCK-----\n\nlQOYBF" + b64 + "\n-----END PGP PRIVATE KEY BLOCK-----", b64},
		"XML password element":  {"<server><id>repo</id><password>" + rnd[:20] + "</password></server>", rnd[:20]},
		"Docker config auth":    {`{"auths":{"https://index.docker.io/v1/":{"auth":"` + b64 + `"}}}`, b64},
		"kubeconfig client-key": {"    client-key-data: " + b64 + b64, b64 + b64},
		"PHP array password":    {`'password' => '` + rnd[:20] + `',`, rnd[:20]},
		"ODBC Pwd=":             {"Driver={SQL Server};Server=db;Uid=sa;Pwd=" + rnd[:20] + ";", rnd[:20]},
		"MYSQL_PWD env":         {"MYSQL_PWD=" + rnd[:20], rnd[:20]},
		"mysql -p<password>":    {"mysql -uroot -p" + rnd[:20] + " app", rnd[:20]},
		"sshpass -p":            {"sshpass -p " + rnd[:20] + " ssh root@host", rnd[:20]},
		"Authorization ApiKey":  {"Authorization: ApiKey " + b64, b64},
		// Vendor prefixes.
		"Vault token hvs.":    {"VAULT_TOKEN_VALUE hvs." + rnd[:24] + "AAAA", rnd[:24]},
		"age secret key":      {"AGE-SECRET-KEY-1" + strings.ToUpper(rnd[:40]) + "QQQQQQQQQQQQQQQQQQ", strings.ToUpper(rnd[:40])},
		"Anthropic key alone": {"key is sk-ant-api03-" + rnd + "-" + rnd[:20] + "AA", rnd},
		"GitLab runner token": {"glrt-" + rnd[:20], rnd[:20]},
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

// Confirm: Gubern's own key shapes stay redacted in the contexts the
// earlier rounds fixed, so the new patterns didn't regress them.
func TestE3R6_Redact_OwnKeysStillRedacted(t *testing.T) {
	b := make([]byte, 40)
	_, _ = rand.Read(b)
	h := hex.EncodeToString(b)
	key := h[:16] + "." + h[16:80]
	for _, line := range []string{
		"X-API-Key: " + key,
		`{"Authorization":"Bearer ` + key + `"}`,
		"master key: " + h[:64],
		"https://u:" + h[:20] + "@host/x",
	} {
		out := Redact(line)
		if strings.Contains(out, h[16:80]) || strings.Contains(out, h[:20]+"@") {
			t.Errorf("FINDING: %q is not redacted: %q", line, out)
		}
	}
}
