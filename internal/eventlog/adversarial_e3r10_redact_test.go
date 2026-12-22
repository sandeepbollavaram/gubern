package eventlog

// Tenth E3 core security review (2026-11-28): the redactor after R9-8
// (weakValueRedaction) and R9-9 (strong unquoted values to the end of the
// line). Tool-call arguments are stored as JSON (cmd/eventlog.go redacts
// RawArgs), so JSON spellings matter as much as config spellings. A test
// that shows a real problem FAILS with a message starting "FINDING:"; a
// test that confirms a property passes.

import (
	"strings"
	"testing"
)

// camelCase credential names, the usual JSON and JavaScript spelling.
// strongKeyNames needs a separator before secret/token/auth ("_token"),
// and the weak names need a word boundary, so "accessToken" matches
// neither: the value passes whole unless a vendor prefix catches it.
func TestE3R10_Redact_CamelCaseTokenNamesPass(t *testing.T) {
	cases := []struct{ line, secret string }{
		{`{"accessToken": "q8Zr2LmT0vXy7KpN4sWd"}`, "q8Zr2LmT0vXy7KpN4sWd"},
		{`{"refreshToken":"1//0gHk3Lr9Q2xYzW8vUt"}`, "1//0gHk3Lr9Q2xYzW8vUt"},
		{`authToken=Zx81mPq0Lw2Rt7Yb`, "Zx81mPq0Lw2Rt7Yb"},
		{`{"sessionToken": "Fw9aQk2Lm8Rt3Yx7Vb1N"}`, "Fw9aQk2Lm8Rt3Yx7Vb1N"},
		{`apiToken: Hq7Wm2Kz9Lp4Rx8T`, "Hq7Wm2Kz9Lp4Rx8T"},
		{`{"appSecret":"b7Kx2Qm9Lz4Wr8Tp3Nv"}`, "b7Kx2Qm9Lz4Wr8Tp3Nv"},
		{`{"botToken": "Pz4Lq8Wm2Kx7Rt9Yb3N"}`, "Pz4Lq8Wm2Kx7Rt9Yb3N"},
	}
	var leaked []string
	for _, c := range cases {
		if got := Redact(c.line); strings.Contains(got, c.secret) {
			leaked = append(leaked, got)
		}
	}
	if len(leaked) > 0 {
		t.Errorf("FINDING (Low): %d of %d camelCase credential names pass the redactor whole (no separator before "+
			"Token/Secret, no word boundary for the weak names): %s", len(leaked), len(cases), strings.Join(leaked, " | "))
	}
}

// A quoted value stops at the first backslash ("[^\"\\\n]+"), so a JSON-
// escaped password (a backslash, an escaped quote) is hidden only up to
// the escape; the rest of the password reaches events. Windows domain
// passwords and generated passwords often hold a backslash or quote.
func TestE3R10_Redact_JSONEscapedPasswordTail(t *testing.T) {
	cases := []struct{ line, tail string }{
		{`{"password":"C0rp\\Adm1n-Xq7Wz2"}`, `Adm1n-Xq7Wz2`},
		{`{"db_password": "pa\"ss-9f8e7d6c5b4a"}`, `ss-9f8e7d6c5b4a`},
		{`{"api_key":"ab&cd-0f9a8b7c6d5e4f3a"}`, `cd-0f9a8b7c6d5e4f3a`},
	}
	var leaked []string
	for _, c := range cases {
		if got := Redact(c.line); strings.Contains(got, c.tail) {
			leaked = append(leaked, got)
		}
	}
	if len(leaked) > 0 {
		t.Errorf("FINDING (Low): %d of %d JSON-escaped secret values are redacted only up to their first backslash; the rest "+
			"is kept: %s", len(leaked), len(cases), strings.Join(leaked, " | "))
	}
}

// An unquoted strong value whose second character is a quote, backslash
// or <|> doesn't reach the {3,} run, so nothing at all is redacted.
func TestE3R10_Redact_UnquotedStrongValueWithEarlyQuote(t *testing.T) {
	cases := []struct{ line, secret string }{
		{`DB_PASSWORD=a'Zq7Wm2Kx9Lp4`, `Zq7Wm2Kx9Lp4`},
		{`password: x\Zq7Wm2Kx9Lp4Rt`, `Zq7Wm2Kx9Lp4Rt`},
		{`API_KEY=k|Zq7Wm2Kx9Lp4Rt8`, `Zq7Wm2Kx9Lp4Rt8`},
	}
	var leaked []string
	for _, c := range cases {
		if got := Redact(c.line); strings.Contains(got, c.secret) {
			leaked = append(leaked, got)
		}
	}
	if len(leaked) > 0 {
		t.Errorf("FINDING (Low): %d of %d unquoted strong-name values with a quote, backslash or | early in the value are not "+
			"redacted at all: %s", len(leaked), len(cases), strings.Join(leaked, " | "))
	}
}

// Ordinary settings a person reads in a config diff or a log: a name
// ending in _auth/_token/_pass is a strong name, so a boolean or a count
// after it is hidden. Reported only where it hides something a person
// needs (an auth switch being turned off).
func TestE3R10_Redact_StrongNameSettingsHidden(t *testing.T) {
	cases := []string{
		"require_auth: false",
		"basic_auth = off",
		"skip_auth=true",
		"max_token=4096",
	}
	var hidden []string
	for _, c := range cases {
		if got := Redact(c); got != c {
			hidden = append(hidden, c+" -> "+got)
		}
	}
	if len(hidden) > 0 {
		t.Errorf("FINDING (Low, usability): %d of %d ordinary settings are blanked because their names end in a strong "+
			"suffix; a run's events show \"require_auth: [REDACTED]\" where the person needs to see auth being switched off: %s",
			len(hidden), len(cases), strings.Join(hidden, " | "))
	}
}

// Control: the R9-8/R9-9 forms and ordinary text still behave.
func TestE3R10_Redact_R9FormsHold(t *testing.T) {
	for _, c := range []struct{ line, secret string }{
		{"password: correct horse battery staple", "horse battery staple"},
		{"token: 839201746583920174", "839201746583920174"},
		{"secret: qwhzkfmvplrtxbn", "qwhzkfmvplrtxbn"},
		{`"client_secret": "Zq7Wm2Kx9Lp4Rt8Yb3Nv"`, "Zq7Wm2Kx9Lp4Rt8Yb3Nv"},
		{"AWS_SECRET_ACCESS_KEY=wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "wJalrXUtnFEMI"},
	} {
		if got := Redact(c.line); strings.Contains(got, c.secret) {
			t.Errorf("regression: %q -> %q", c.line, got)
		}
	}
	for _, s := range []string{"token: 1532 of 8192", "auth: required", "--- PASS: TestX (0.01s)", "PWD=/home/user/src"} {
		if got := Redact(s); got != s {
			t.Errorf("regression (false positive): %q -> %q", s, got)
		}
	}
}
