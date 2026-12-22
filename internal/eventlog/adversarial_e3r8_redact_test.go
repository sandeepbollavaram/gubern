package eventlog

// Eighth E3 core security review (2026-11-28): the redactor after R7-3, in
// both directions. False negatives are credential shapes that pass through;
// false positives are ordinary, non-secret event text a person needs that
// the redactor blanks (a usability bug, reported as Low). A test that shows
// a real problem FAILS with a message starting "FINDING:".

import (
	"strings"
	"testing"
)

// Ordinary output an agent produces while it works (test runs, environment
// dumps, logs, compiler and grep output). None of it holds a secret.
func TestE3R8_Redact_FalsePositivesOnOrdinaryText(t *testing.T) {
	cases := []struct{ name, line, keep string }{
		{"go test -v PASS line", "--- PASS: TestParseConfig (0.00s)", "TestParseConfig"},
		{"go test summary PASS", "PASS: TestParseConfig/empty_input", "TestParseConfig"},
		{"tap/mocha style pass", "pass: should_render_header", "should_render_header"},
		{"env dump PWD", "PWD=/home/dev/project", "/home/dev/project"},
		{"env dump OLDPWD", "OLDPWD=/home/dev", "/home/dev"},
		{"auth mode setting", "auth: required", "required"},
		{"oauth flag", "oauth=enabled", "enabled"},
		{"token count", "token: 1532 of 8192", "1532"},
		{"secret count", "secret: none found in 42 files", "none"},
		{"timestamped log line", "10:20:30:450:INFO:Started server", "Started"},
		{"grep -n over yaml", "deploy.yaml:12:image:nginx:1.25.3", "1.25.3"},
		{"credentials status", "credentials: not configured", "configured"},
		{"passphrase prompt help", "--passphrase-file /etc/backup/pass.txt", "/etc/backup"},
	}
	for _, c := range cases {
		got := Redact(c.line)
		if !strings.Contains(got, c.keep) {
			t.Errorf("FINDING (Low, false positive): %s: %q became %q, hiding %q, which is not a secret", c.name, c.line, got, c.keep)
		}
	}
}

// Documented vendor shapes and file formats that still pass (names that
// aren't secret-named, so the generic key=value rule can't catch them).
func TestE3R8_Redact_MoreShapes(t *testing.T) {
	cases := []struct{ name, line, secret string }{
		{"New Relic user key", "using " + "NRAK-" + "NOTAREALKEYNOTAREALKEYNOTAR", "NRAK-" + "NOTAREALKEYNOTAREALKEYNOTAR"},
		{"Grafana service account token", "glsa_" + "Zq8LmN2pVx77YtRwAb3Cd4Ef5Gh6Ij7K_1a2b3c4d", "glsa_" + "Zq8LmN2pVx77YtRwAb3Cd4Ef5Gh6Ij7K_1a2b3c4d"},
		{"Mapbox secret token", "MAPBOX=sk.eyJ1IjoiYm9iIiwiYSI6ImNrMTIzNDU2Nzg5MCJ9.Zq8LmN2pVx77YtRwAb3Cd4", "sk.eyJ1IjoiYm9iIiwiYSI6ImNrMTIzNDU2Nzg5MCJ9.Zq8LmN2pVx77YtRwAb3Cd4"},
		{"Square OAuth secret", "sq0csp-Zq8LmN2pVx77YtRwAb3Cd4Ef5Gh6Ij7KlMnOp", "sq0csp-Zq8LmN2pVx77YtRwAb3Cd4Ef5Gh6Ij7KlMnOp"},
		{"Doppler service token", "dp.st.prd.Zq8LmN2pVx77YtRwAb3Cd4Ef5Gh6Ij7KlMnOpQr", "dp.st.prd.Zq8LmN2pVx77YtRwAb3Cd4Ef5Gh6Ij7KlMnOpQr"},
		{"Pulumi access token", "pul-" + "1a2b3c4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b", "pul-" + "1a2b3c4d5e6f7a8b9c0d1e2f3a4b5c6d7e8f9a0b"},
		{"Terraform Cloud token", "abcdEFGH12345.atlasv1.Zq8LmN2pVx77YtRwAb3Cd4Ef5Gh6Ij7KlMnOpQrStUvWxYz012345", "Zq8LmN2pVx77YtRwAb3Cd4Ef5Gh6Ij7KlMnOpQrStUvWxYz012345"},
		{"Braintree access token", "access_token$production$x7y8z9w0v1u2t3s4$0123456789abcdef0123456789abcdef", "0123456789abcdef0123456789abcdef"},
		{"Fly.io token", "FlyV1 fm2_lJPECAAAAAAAAZq8LmN2pVx77YtRwAb3Cd4Ef5Gh6Ij7KlMnOp", "fm2_lJPECAAAAAAAAZq8LmN2pVx77YtRwAb3Cd4Ef5Gh6Ij7KlMnOp"},
		{"bare Bearer in a log", `request failed: header "Bearer Zq8LmN2pVx77YtRwAb3Cd4Ef5" rejected`, "Zq8LmN2pVx77YtRwAb3Cd4Ef5"},
		{"PuTTY private key lines", "Private-Lines: 1\nAAAAIQCZq8LmN2pVx77YtRwAb3Cd4Ef5Gh6Ij7KlMnOpQrStUv==\nPrivate-MAC: 0123", "AAAAIQCZq8LmN2pVx77YtRwAb3Cd4Ef5Gh6Ij7KlMnOpQrStUv"},
		{"wireguard PrivateKey", "PrivateKey = yAnz5TF+lXXJte14tji3zlMNq+hd2rYUIgJBgB3fBmk=", "yAnz5TF+lXXJte14tji3zlMNq+hd2rYUIgJBgB3fBmk"},
	}
	for _, c := range cases {
		if got := Redact(c.line); strings.Contains(got, c.secret) {
			t.Errorf("FINDING: %s passes the redactor: %q", c.name, got)
		}
	}
}
