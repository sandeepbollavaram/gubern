package eventlog

// Ninth E3 core security review (2026-11-28): the redactor's strong/weak
// split after R8-5. A weak name (secret, token, auth, credentials) redacts
// only a value looksSecret accepts; a strong name redacts its value "to the
// next space" when unquoted. A test that shows a real problem FAILS with a
// message starting "FINDING:"; a test that confirms a property passes.

import (
	"strings"
	"testing"
)

// Real secrets of shapes looksSecret rejects, behind a weak name: all
// digits (no letter), letters and separators under 20 characters (no
// digit), and an unquoted multi-word passphrase (YAML allows spaces in a
// plain scalar).
func TestE3R9_Redact_WeakNameSecretsLooksSecretRejects(t *testing.T) {
	cases := []struct{ name, line, secret string }{
		{"numeric token", "token: 839201746583920174", "839201746583920174"},
		{"numeric auth code", "auth=58302917465839", "58302917465839"},
		{"letters-only secret", "secret: qwhzkfmvplrtxbn", "qwhzkfmvplrtxbn"},
		{"hyphenated secret", "secret=vexing-quartz-fjord", "vexing-quartz-fjord"},
		{"yaml passphrase secret", "secret: correct horse battery staple", "horse battery staple"},
	}
	var leaked []string
	for _, c := range cases {
		if got := Redact(c.line); strings.Contains(got, c.secret) {
			leaked = append(leaked, c.name+": "+got)
		}
	}
	if len(leaked) > 0 {
		t.Errorf("FINDING (Low): %d of %d weak-name secrets pass the redactor because looksSecret rejects their shape: %s",
			len(leaked), len(cases), strings.Join(leaked, " | "))
	}
}

// A strong name with an unquoted value that has spaces (YAML plain scalar,
// .env without quotes, a log line): only the first word is redacted.
func TestE3R9_Redact_StrongNameUnquotedPassphraseWithSpaces(t *testing.T) {
	cases := []struct{ line, rest string }{
		{"password: correct horse battery staple", "horse battery staple"},
		{"DB_PASSWORD=my long pass phrase 42", "long pass phrase"},
		{"api_key: sk live 0f9a8b7c6d5e4f3a2b1c", "0f9a8b7c6d5e4f3a2b1c"},
	}
	var leaked []string
	for _, c := range cases {
		if got := Redact(c.line); strings.Contains(got, c.rest) {
			leaked = append(leaked, got)
		}
	}
	if len(leaked) > 0 {
		t.Errorf("FINDING (Low): a strong-name value with spaces is redacted only to its first space; the rest of the "+
			"passphrase reaches events and logs: %s", strings.Join(leaked, " | "))
	}
}

// Control: the R8-5 false-positive fixes still hold, and the ordinary
// strong forms still redact.
func TestE3R9_Redact_StrongFormsStillRedact(t *testing.T) {
	for _, line := range []string{
		`password: "correct horse battery staple"`,
		"GITHUB_TOKEN=ghp_" + "0123456789abcdefghijABCDEFGHIJ012345",
		"token: a1b2c3d4e5f6g7h8",
		`{"secret":"s3cr3t-value-x9"}`,
	} {
		if got := Redact(line); got == line {
			t.Errorf("control: %q was not redacted", line)
		}
	}
	for _, line := range []string{"token: 1532 of 8192", "auth: required"} {
		if got := Redact(line); got != line {
			t.Errorf("control: ordinary text %q became %q", line, got)
		}
	}
}
