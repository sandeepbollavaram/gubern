package audit

import (
	"os"
	"strings"
	"testing"
)

// The legacy depth test checks the duplicate-key case of the same walk.
func duplicateKeys(line []byte) bool { return entryKeyIssue(line) == "duplicate JSON key" }

func TestEntryFieldNamesOnlyAffectVerification(t *testing.T) {
	for _, key := range []string{"Actor", "ſeq", "Kid", "approved_by", `\u0041CTOR`} {
		t.Run(key, func(t *testing.T) {
			l, p := fgLog(t)
			if err := l.Append(t.Context(), "agent", "x", "r", nil); err != nil {
				t.Fatal(err)
			}
			line := readLines(t, p)[0]
			extra := `"` + key + `":"other",`
			if key == "ſeq" {
				extra = `"ſeq":1,`
			}
			if key == "Kid" {
				extra = `"Kid":"",`
			}
			edited := "{" + extra + line[1:] + "\n"
			if err := os.WriteFile(p, []byte(edited), 0600); err != nil {
				t.Fatal(err)
			}
			reopened, err := NewLog(p, []byte("k"))
			if err != nil {
				t.Fatal(err)
			}
			if err := reopened.Append(t.Context(), "agent", "after", "r", nil); err != nil {
				t.Fatal(err)
			}
			if got, err := reopened.Query(QueryFilter{}); err != nil || len(got) != 2 {
				t.Fatalf("query: %d, %v", len(got), err)
			}
			for _, err := range []error{reopened.Verify(), reopened.Rekey([]byte("new"))} {
				if err == nil || !strings.Contains(err.Error(), "chain broken at entry 1: unknown JSON field (entry modified)") {
					t.Fatalf("unexpected verification result: %v", err)
				}
			}
		})
	}
}

func TestEntryDetailAllowsCaseVariants(t *testing.T) {
	l, p := fgLog(t)
	detail := map[string]any{"ACTOR": 1, "actor": 2, "ſeq": true, "seq": false, "approved_by": "owner"}
	if err := l.Append(t.Context(), "owner", "breakglass.open", "incident", detail); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewLog(p, []byte("k"))
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.Verify(); err != nil {
		t.Fatal(err)
	}
}
