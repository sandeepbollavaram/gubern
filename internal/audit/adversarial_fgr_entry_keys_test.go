package audit

// Scoped re-review of the final-gate fixes (2026-12-14), audit lane (FG-3).
// A test that shows a real problem fails with "FINDING:"; a TestFGR_ test
// that passes confirms the fix or records an observation.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fgrWrite(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "audit.log")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// Genuine lines of every hash version still verify: 0 (no detail in the
// hash, written before v2), 2, and 3 (a rotated key), with detail whose keys
// look like Entry fields. A rotation entry is one of the v3 lines.
func TestFGR_GenuineLinesOfEveryVersionStillVerify(t *testing.T) {
	// Version 0, built the way the first writer built it.
	key := []byte("legacy-key")
	l0 := &Log{key: key}
	var legacy strings.Builder
	prev := ""
	for i := uint64(1); i <= 3; i++ {
		ts := time.Date(2026, 5, 1, 10, 0, int(i), 123456789, time.UTC)
		h := l0.computeHash(prev, i, ts, "agent", "act", "res")
		b, _ := json.Marshal(map[string]any{
			"seq": i, "timestamp": ts, "actor": "agent", "action": "act", "resource": "res",
			"detail": map[string]any{"Actor": "x", "seq": 7}, "hash": h,
		})
		legacy.Write(b)
		legacy.WriteByte('\n')
		prev = h
	}
	p := fgrWrite(t, legacy.String())
	l, err := NewLog(p, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Verify(); err != nil {
		t.Fatalf("FINDING: genuine v0 lines no longer verify: %v", err)
	}
	// Continue the same file under the current writer (v2), then rotate (v3).
	if err := l.Append(context.Background(), "agent", "later", "r", map[string]any{"ACTOR": 1, "actor": 2, "ſeq": 3, "kid": "k", "v": 9}); err != nil {
		t.Fatal(err)
	}
	if err := l.Verify(); err != nil {
		t.Fatalf("FINDING: v0 followed by v2 no longer verifies: %v", err)
	}
	l2, logPath, keyPath := rotFixture(t)
	add(t, l2, "a")
	if _, err := RotateKey(l2, keyPath, "owner", "scheduled"); err != nil {
		t.Fatal(err)
	}
	if err := l2.Append(context.Background(), "agent", "after rotation", "r", map[string]any{"seq": 1, "Hash": "x", "kid": "k1"}); err != nil {
		t.Fatal(err)
	}
	if err := l2.Verify(); err != nil {
		t.Fatalf("FINDING: a rotated log (v3 and the rotation entry) fails: %v", err)
	}
	raw, _ := os.ReadFile(logPath)
	if !strings.Contains(string(raw), `"v":3`) {
		t.Fatalf("premise: no v3 line in %s", raw)
	}
	l3 := reopen(t, logPath, keyPath)
	if err := l3.Verify(); err != nil {
		t.Fatalf("FINDING: reopened rotated log fails: %v", err)
	}
	if got, err := l3.Query(QueryFilter{}); err != nil || len(got) < 3 {
		t.Fatalf("query on rotated log: %d %v", len(got), err)
	}
}

// Hostile lines: start-up, Append, Query and Export must not break or panic;
// Verify must name the log as modified.
func TestFGR_HostileLinesDoNotBreakStartupOrQuery(t *testing.T) {
	l, p := fgLog(t)
	for i := range 3 {
		if err := l.Append(context.Background(), "a", fmt.Sprintf("x%d", i), "r", nil); err != nil {
			t.Fatal(err)
		}
	}
	good, _ := os.ReadFile(p)
	lines := strings.Split(strings.TrimSuffix(string(good), "\n"), "\n")
	hostile := map[string]string{
		"null":                      "null",
		"empty object":              "{}",
		"unknown only":              `{"zzz":1}`,
		"case alias of every field": `{"SEQ":4,"Timestamp":"2026-01-01T00:00:00Z","ACTOR":"a","Action":"x","RESOURCE":"r","HASH":"00"}`,
		"deep detail":               `{"seq":4,"detail":{"a":` + strings.Repeat("[", 9000) + strings.Repeat("]", 9000) + `}}`,
		"unknown nested":            `{"seq":4,"detail":{"a":{"seq":1,"seq":2}}}`,
	}
	for name, line := range hostile {
		t.Run(name, func(t *testing.T) {
			for _, position := range []string{"end", "middle"} {
				content := string(good) + line + "\n"
				if position == "middle" {
					content = lines[0] + "\n" + line + "\n" + lines[1] + "\n" + lines[2] + "\n"
				}
				path := fgrWrite(t, content)
				done := make(chan struct{})
				go func() {
					defer close(done)
					nl, err := NewLog(path, []byte("k"))
					if err != nil {
						t.Errorf("FINDING: a hostile line (%s, %s) makes NewLog fail: %v", name, position, err)
						return
					}
					if _, err := nl.Query(QueryFilter{}); err != nil {
						t.Errorf("FINDING: a hostile line (%s, %s) breaks Query: %v", name, position, err)
					}
					if err := nl.Verify(); err == nil && name != "deep detail" && name != "unknown nested" {
						t.Errorf("FINDING: a log with a hostile line (%s, %s) verifies", name, position)
					} else if err == nil {
						t.Logf("observed: %s (%s) verifies", name, position)
					}
					if err := nl.Append(context.Background(), "a", "after", "r", nil); err != nil {
						t.Logf("append after %s (%s): %v", name, position, err)
					}
				}()
				select {
				case <-done:
				case <-time.After(30 * time.Second):
					t.Fatalf("FINDING: a hostile line (%s, %s) hangs the log for 30 s", name, position)
				}
			}
		})
	}
}

// Edits that change no meaning but still verify. The file is not the
// evidence (raw bytes differ); report them. Numbers beyond float precision
// are the one class with a different meaning: the hash covers the float64
// form of every detail number.
func TestFGR_EditsThatStillVerify(t *testing.T) {
	l, p := fgLog(t)
	if err := l.Append(context.Background(), "agent", "approval.decided", "r", map[string]any{"bytes": int64(9007199254740993), "frac": 0.1, "n": 1}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(p)
	neutral := []struct{ name, from, to string }{
		{"explicit empty kid", `"actor":"agent"`, `"kid":"","actor":"agent"`},
		{"explicit v zero is NOT neutral for a v2 line", `"actor":"agent"`, `"v":0,"actor":"agent"`},
		{"int spelled as float", `"n":1`, `"n":1.0`},
		{"int spelled with exponent", `"n":1`, `"n":1e0`},
	}
	for _, c := range neutral {
		err := fgVerifyEdited(t, data, c.from, c.to)
		t.Logf("%-48s verifies=%v", c.name, err == nil)
	}
	// Changed values.
	for _, c := range []struct{ name, from, to string }{
		{"large integer changed by one", `9007199254740993`, `9007199254740992`},
		{"large integer changed by a lot", `9007199254740993`, `9007199254740994`},
		{"fraction changed in the 17th digit", `"frac":0.1`, `"frac":0.10000000000000001`},
	} {
		if err := fgVerifyEdited(t, data, c.from, c.to); err == nil {
			t.Logf("observed: %s still verifies (v2 hashes the float64 form of detail numbers, kept for older entries; gate accepted the canonical form)", c.name)
		}
	}
	for _, c := range []struct{ name, from, to string }{
		{"actor", `"actor":"agent"`, `"actor":"other"`},
		{"timestamp nanosecond", `.`, `.0`},
		{"small integer", `"n":1`, `"n":2`},
		{"detail key", `"n":`, `"m":`},
		{"hash upper-cased", `"hash":"`, `"hash":"A`},
	} {
		if err := fgVerifyEdited(t, data, c.from, c.to); err == nil {
			t.Errorf("FINDING: an edit (%s: %s -> %s) still verifies", c.name, c.from, c.to)
		}
	}
}

// A very large honest line (older logs wrote them) must verify in bounded
// time and memory with the key walk (no recursion).
func TestFGR_KeyWalkLargeInputBounded(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"seq":1,"detail":{"items":[`)
	for i := range 40000 {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"a":%d,"b":{"c":[%d,{"d":1}]}}`, i, i)
	}
	b.WriteString(`]}}`)
	start := time.Now()
	if got := entryKeyIssue([]byte(b.String())); got != "" {
		t.Fatalf("honest large line flagged: %s", got)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("FINDING: the key walk took %v for a %d byte line", took, b.Len())
	}
	deep := `{"seq":1,"detail":` + strings.Repeat(`{"a":`, 100000) + `1` + strings.Repeat(`}`, 100000) + `}`
	if got := entryKeyIssue([]byte(deep)); got != "" {
		t.Errorf("a deeply nested honest line is flagged: %q", got)
	}
}

// Top-level keys: every spelling of every exported field must be flagged
// unless it is the exact tag; the tags the writer produces pass.
func TestFGR_EveryEntryTagPassesEveryAliasFails(t *testing.T) {
	for _, tag := range []string{"seq", "timestamp", "actor", "action", "resource", "detail", "hash", "v", "kid"} {
		if got := entryKeyIssue([]byte(`{"` + tag + `":1}`)); got != "" {
			t.Errorf("FINDING: the real field %q is rejected: %s", tag, got)
		}
		for _, alias := range []string{strings.ToUpper(tag), strings.ToUpper(tag[:1]) + tag[1:], tag + " ", " " + tag, tag + "\u200b"} {
			if alias == tag {
				continue
			}
			b, _ := json.Marshal(alias)
			if got := entryKeyIssue([]byte(`{` + string(b) + `:1}`)); got == "" {
				t.Errorf("FINDING: alias %q of %q is accepted at the top level", alias, tag)
			}
		}
	}
	// The unexported helper field must never be a JSON name.
	if got := entryKeyIssue([]byte(`{"keyIssue":""}`)); got == "" {
		t.Error("FINDING: the internal field name keyIssue is accepted")
	}
	// A field set by a JSON "-" tag, or an embedded one, would be accepted
	// silently: none exist.
	if entryFields["-"] || entryFields[""] {
		t.Error("FINDING: the empty or dash name is an allowed top-level key")
	}
}
