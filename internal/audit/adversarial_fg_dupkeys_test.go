package audit

// Final security gate (2026-12-14, added scope): the E10R2-7 fix
// (duplicateKeys) and normalizedDetail. A test that shows a real problem
// fails with "FINDING:".

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fgLog(t *testing.T) (*Log, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "audit.log")
	l, err := NewLog(p, []byte("k"))
	if err != nil {
		t.Fatal(err)
	}
	return l, p
}

func fgVerifyEdited(t *testing.T, data []byte, from, to string) error {
	t.Helper()
	edited := strings.Replace(string(data), from, to, 1)
	if edited == string(data) {
		t.Fatalf("premise: %q not found in %s", from, data)
	}
	p := filepath.Join(t.TempDir(), "edited.log")
	if err := os.WriteFile(p, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := NewLog(p, []byte("k"))
	if err != nil {
		t.Fatal(err)
	}
	return l.Verify()
}

// Exact duplicates are caught at any depth, whatever their escape spelling.
func TestFG_DuplicateKeysCaughtAnyDepthAndSpelling(t *testing.T) {
	l, p := fgLog(t)
	if err := l.Append(context.Background(), "agent", "x", "r", map[string]any{"k": "good", "n": map[string]any{"a": []any{map[string]any{"b": "c"}}}}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(p)
	for _, c := range []struct{ from, to string }{
		{`"actor":"agent"`, `"actor":"mallory","actor":"agent"`},
		{`"k":"good"`, `"k":"evil","k":"good"`},
		{`"b":"c"`, `"b":"x","b":"c"`},
	} {
		if fgVerifyEdited(t, data, c.from, c.to) == nil {
			t.Errorf("duplicate %s still verifies", c.to)
		}
	}
	if err := l.Verify(); err != nil {
		t.Fatalf("an honest log no longer verifies: %v", err)
	}
}

// FG-AU-1: encoding/json matches an Entry field case-insensitively (and
// folds the Kelvin sign and long s), and ignores unknown fields. So a line
// can still carry a second spelling of a signed field, or a new field, and
// verify: Go reads the signed value, while a raw reader (grep, jq, a
// case-insensitive tool that keeps the first) sees the added text.
func TestFG_CaseFoldedOrUnknownKeysStillVerify(t *testing.T) {
	l, p := fgLog(t)
	if err := l.Append(context.Background(), "agent", "approval.decided", "r", map[string]any{"k": "good"}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(p)
	for _, c := range []struct{ name, from, to string }{
		{"case-variant duplicate of a signed field", `"actor":"agent"`, `"ACTOR":"mallory","actor":"agent"`},
		{"long-s fold of seq", `"seq":`, `"ſeq":99,"seq":`},
		{"unknown top-level field", `"actor":"agent"`, `"approved_by":"owner","actor":"agent"`},
	} {
		if fgVerifyEdited(t, data, c.from, c.to) == nil {
			t.Errorf("FINDING: an edited log line still verifies (%s: %s); duplicateKeys compares exact decoded keys and Entry decoding ignores unknown fields (audit/bounds.go duplicateKeys, log.go readAll)", c.name, c.to)
		}
	}
}

// normalizedDetail keeps a large integer's spelling in the line and the hash
// stays the float canonical form, so new entries verify and the chain stays
// compatible with older entries.
func TestFG_NormalizedDetailVerifies(t *testing.T) {
	l, p := fgLog(t)
	for _, d := range []map[string]any{
		{"big": int64(9007199254740993), "u": uint64(18446744073709551615)},
		{"f": 1.5, "neg": math.Copysign(0, -1), "e": 1e21, "s": "\xff\xfe", "\xff": 1, "\xfe": 2},
		{"nested": map[string]any{"x": []any{1, "2", true, nil}}},
	} {
		if err := l.Append(context.Background(), "a", "x", "r", d); err != nil {
			t.Fatalf("append %v: %v", d, err)
		}
	}
	if err := l.Verify(); err != nil {
		t.Fatalf("new entries don't verify: %v", err)
	}
	raw, _ := os.ReadFile(p)
	if !strings.Contains(string(raw), "9007199254740993") {
		t.Errorf("the large integer's spelling was not kept: %s", raw)
	}
	l2, err := NewLog(p, []byte("k"))
	if err != nil {
		t.Fatal(err)
	}
	if err := l2.Verify(); err != nil {
		t.Fatalf("reopened log doesn't verify: %v", err)
	}
}
