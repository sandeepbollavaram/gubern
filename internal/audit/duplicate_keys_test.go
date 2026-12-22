package audit

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestDuplicateKeysOnlyBreakVerification(t *testing.T) {
	for _, tc := range []struct{ name, before, after string }{
		{"top", `"actor":"middle"`, `"actor":"other","actor":"middle"`},
		{"nested array", `"a":1`, `"a":9,"a":1`},
		{"escaped", `"a":1`, `"a":9,"\u0061":1`},
		{"surrogate", `"🌱":2`, `"\ud83c\udf31":0,"🌱":2`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, path := r2Log(t)
			for _, actor := range []string{"first", "middle", "last"} {
				detail := map[string]any{"list": []any{map[string]any{"a": 1, "🌱": 2}}}
				if err := l.Append(t.Context(), actor, "x", "r", detail); err != nil {
					t.Fatal(err)
				}
			}
			lines := readLines(t, path)
			if !strings.Contains(lines[1], tc.before) {
				t.Fatal("missing test key")
			}
			lines[1] = strings.Replace(lines[1], tc.before, tc.after, 1)
			if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			reopened, err := NewLog(path, []byte("k"))
			if err != nil {
				t.Fatal(err)
			}
			if err := reopened.Append(t.Context(), "after", "x", "r", nil); err != nil {
				t.Fatal(err)
			}
			if entries, err := reopened.Query(QueryFilter{}); err != nil || len(entries) != 4 || entries[1].Actor != "middle" {
				t.Fatalf("query: %+v %v", entries, err)
			}
			for _, err := range []error{reopened.Verify(), reopened.Rekey([]byte("other"))} {
				if err == nil || !strings.Contains(err.Error(), "chain broken at entry 2: duplicate JSON key (entry modified)") {
					t.Fatalf("expected entry 2 modification, got %v", err)
				}
			}
		})
	}
}

func TestAppendWritesUniqueKeys(t *testing.T) {
	l, path := r2Log(t)
	for _, detail := range []map[string]any{
		{"huge": strings.Repeat("🌱", maxDetailBytes), "retained": "abc"},
		{"deep": r2Nest(900)},
		{"a": 1, "A": 2, `\u0061`: 3, "é": 4, "e\u0301": 5},
		{"\xff": 1, "\xfe": 2, "�": 3, "value": "\xff"},
		{"raw": json.RawMessage(`[{"a":0,"\u0061":1},{"a":2}]`)},
		{"large": uint64(1<<63 + 1)},
	} {
		if err := l.Append(t.Context(), "a", "x", "r", detail); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Verify(); err != nil {
		t.Fatal(err)
	}
	lines := readLines(t, path)
	if !strings.Contains(lines[len(lines)-1], "9223372036854775809") {
		t.Fatal("lost integer precision")
	}
}

func TestDuplicateKeysLegacyDepth(t *testing.T) {
	wrap := func(s string) []byte {
		return []byte(strings.Repeat("[", 4096) + s + strings.Repeat("]", 4096))
	}
	if duplicateKeys(wrap(`{"a":{"a":1},"A":[{"a":1},{"a":2}]}`)) {
		t.Fatal("keys in separate objects or with different case are distinct")
	}
	if !duplicateKeys(wrap(`{"a":0,"\u0061":1}`)) {
		t.Fatal("missed a deeply nested duplicate")
	}
}
