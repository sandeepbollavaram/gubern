package eventlog

// Seventh E3 core security review (2026-11-28): more credential shapes
// against the redactor after the round-6 additions (R6-7), in JSON, YAML,
// env and CLI contexts. A test that shows a real problem FAILS with a
// message starting "FINDING:".

import (
	"strings"
	"testing"
)

func TestE3R7_Redact_MoreShapes(t *testing.T) {
	cases := []struct{ name, line, secret string }{
		// A value with a separator early on: the generic key=value rule needs
		// four "safe" characters first, so nothing at all is redacted.
		{"env value with ; early", `DB_PASSWORD=Xy;9#kLmP2qRt`, `9#kLmP2qRt`},
		{"json value with , early", `{"password": "p,Q7vLm2ZxR8w"}`, `Q7vLm2ZxR8w`},
		{"query value with & early", `password=ab&Zk29Lq0pW7`, `Zk29Lq0pW7`},
		// A quoted passphrase with spaces: only the first word is redacted.
		{"yaml quoted passphrase", `password: "correct horse battery staple"`, `horse battery staple`},
		{"terraform spaced value", `admin_password = "Tr0ub4dor and 3 more words"`, `and 3 more words`},
		// Names the list doesn't have.
		{"DB_PASS env", `DB_PASS=hunter2hunter2`, `hunter2hunter2`},
		{"SMTP_PASS env", `SMTP_PASS=Zq8LmN2pVx`, `Zq8LmN2pVx`},
		{"json pass", `{"user":"bob","pass":"Zq8LmN2pVx"}`, `Zq8LmN2pVx`},
		{"passphrase yaml", `passphrase: Zq8LmN2pVx77`, `Zq8LmN2pVx77`},
		{"credentials json", `{"credentials": "Zq8LmN2pVx77Yt"}`, `Zq8LmN2pVx77Yt`},
		// CLI flags with a space instead of = or :.
		{"--token value", `deploy --token 8f3a9c2e7b1d4f60a5e9`, `8f3a9c2e7b1d4f60a5e9`},
		{"--api-key value", `tool --api-key Zq8LmN2pVx77YtRw`, `Zq8LmN2pVx77YtRw`},
		{"--secret value", `tool --secret Zq8LmN2pVx77YtRw`, `Zq8LmN2pVx77YtRw`},
		{"docker login -p", `docker login -u bob -p Zq8LmN2pVx77YtRw registry.example`, `Zq8LmN2pVx77YtRw`},
		{"docker --password-stdin echo", `echo Zq8LmN2pVx77YtRw | docker login -u bob --password-stdin`, ``},
		{"psql PGPASSWORD inline", `PGPASSWORD=Zq8LmN2pVx77 psql -h db`, `Zq8LmN2pVx77`},
		// YAML block scalar.
		{"yaml block scalar", "password: |\n  Zq8LmN2pVx77YtRw\n", `Zq8LmN2pVx77YtRw`},
		// HTTP headers other than Authorization.
		{"X-Auth-Token header", `X-Auth-Token: Zq8LmN2pVx77YtRw`, `Zq8LmN2pVx77YtRw`},
		{"Authorization Digest", `Authorization: Digest username="bob", response="6629fae49393a05397450978507c4ef1"`, `6629fae49393a05397450978507c4ef1`},
		{"Bearer alone in JSON", `{"Authorization":"Bearer Zq8LmN2pVx77YtRw"}`, `Zq8LmN2pVx77YtRw`},
		// Well-known prefixes.
		{"Anthropic admin key", `sk-ant-admin01-Zq8LmN2pVx77YtRwZq8LmN2pVx77YtRw`, `Zq8LmN2pVx77YtRwZq8LmN2pVx77YtRw`},
		{"Stripe webhook secret", `whsec_Zq8LmN2pVx77YtRwZq8LmN2pVx77YtRw`, `Zq8LmN2pVx77YtRwZq8LmN2pVx77YtRw`},
		{"Databricks token", "dapi" + "0123456789abcdef0123456789abcdef", "dapi" + "0123456789abcdef0123456789abcdef"},
		{"Atlassian API token", `ATATT3xFfGF0Zq8LmN2pVx77YtRwZq8LmN2pVx77YtRw`, `ATATT3xFfGF0Zq8LmN2pVx77YtRwZq8LmN2pVx77YtRw`},
		{"Notion secret", `secret_Zq8LmN2pVx77YtRwZq8LmN2pVx77YtRwZq8LmN2p`, `Zq8LmN2pVx77YtRwZq8LmN2pVx77YtRwZq8LmN2p`},
		{"Postman key", "PMAK-" + `0123456789abcdef01234567-0123456789abcdef0123456789abcdef01`, `0123456789abcdef0123456789abcdef01`},
		{"Cloudflare origin CA", `v1.0-0123456789abcdef01234567-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef`, `0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef`},
		{"OpenRouter key", `sk-or-v1-` + `not-a-real-key-not-a-real-key-not-a-real-key`, `not-a-real-key-not-a-real-key-not-a-real-key`},
		{"GitHub OAuth in URL", `https://x-access-token:ghs_Zq8LmN2pVx77YtRwZq8LmN2pVx77YtRw@github.com/o/r`, `ghs_Zq8LmN2pVx77YtRwZq8LmN2pVx77YtRw`},
		// Escaped JSON in a log line.
		{"escaped json password", `{\"password\":\"Zq8LmN2pVx77\"}`, `Zq8LmN2pVx77`},
		// .pgpass / .my.cnf
		{"pgpass line", `db.example.com:5432:app:bob:Zq8LmN2pVx77YtRw`, `Zq8LmN2pVx77YtRw`},
	}
	var missed []string
	for _, cs := range cases {
		if cs.secret == "" {
			continue
		}
		out := Redact("tool output: " + cs.line + " end")
		if strings.Contains(out, cs.secret) {
			missed = append(missed, cs.name+" -> "+out)
		}
	}
	if len(missed) > 0 {
		t.Errorf("FINDING: %d of %d credential shapes pass the redactor (events, logs, audit details and the model's context keep them):\n  %s",
			len(missed), len(cases)-1, strings.Join(missed, "\n  "))
	}
}
