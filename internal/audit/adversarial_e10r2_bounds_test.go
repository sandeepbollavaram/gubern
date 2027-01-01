package audit

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// E10 scoped re-review: attacks on the audit bounds (bounds.go, log.go).

func r2Log(t *testing.T) (*Log, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "audit.log")
	l, err := NewLog(p, []byte("k"))
	if err != nil {
		t.Fatal(err)
	}
	return l, p
}

func r2Nest(depth int) any {
	var v any = "x"
	for i := 0; i < depth; i++ {
		v = []any{v}
	}
	return v
}

// r2Readable reports whether the log written so far can be reopened and verified.
func r2Readable(p string) error {
	l, err := NewLog(p, []byte("k"))
	if err != nil {
		return err
	}
	return l.Verify()
}

// Append said yes, so the log must stay readable. Detail nesting is not
// bounded by boundDetail: json.Unmarshal refuses more than 10,000 levels, and
// the entry adds one level around the detail.
func TestE10R2_DeepNestingCannotMakeTheLogUnreadable(t *testing.T) {
	// Find, for a nested array of depth d inside the detail, whether Append
	// accepted it but the file can't be read back.
	var bad []int
	for _, d := range []int{100, 5000, 9990, 9997, 9998, 9999, 10000, 10001, 20000} {
		l, p := r2Log(t)
		err := l.Append(context.Background(), "a", "x", "r", map[string]any{"k": r2Nest(d)})
		if err != nil {
			t.Logf("depth %d: Append refused (fine): %.80v", d, err)
			continue
		}
		if rerr := r2Readable(p); rerr != nil {
			t.Logf("depth %d: Append accepted but the log is unreadable: %.120v", d, rerr)
			bad = append(bad, d)
		}
	}
	if len(bad) > 0 {
		t.Fatalf("FINDING: Append accepted details nested %v levels deep and wrote an entry the log can't read back (NewLog fails: the server would not start)", bad)
	}
}

// The truncation path must keep the log readable and the chain intact.
func TestE10R2_HostileDetailShapesStayReadable(t *testing.T) {
	l, p := r2Log(t)
	huge := strings.Repeat("é", 200_000)
	many := map[string]any{}
	for i := 0; i < 5000; i++ {
		many[strings.Repeat("k", 50)+string(rune('A'+i%26))+strings.Repeat("z", i%7)+json.Number(strings.Repeat("1", 1+i%5)).String()+string(rune(0x4e00+i))] = i
	}
	cases := []map[string]any{
		{"k": huge},
		many,
		{huge: 1}, // a huge KEY
		{"detail_truncated": "supplied by the caller", "k": huge},
		{"detail_truncated": map[string]any{"bytes": 1, "sha256": "00"}},
		{"n": uint64(math.MaxUint64), "i": int64(math.MinInt64), "f": 1e308, "tiny": 5e-324},
		{"bin": "\xff\xfe\x00\x01", "k\xff": "v\xff"},
		{"deep": r2Nest(400), "big": huge},
		{"a": []any{huge, huge, huge}},
	}
	for i, d := range cases {
		if err := l.Append(context.Background(), "a", "x", "r", d); err != nil {
			t.Fatalf("case %d refused: %v", i, err)
		}
	}
	if err := l.Verify(); err != nil {
		t.Fatalf("FINDING: verify after hostile details: %v", err)
	}
	if err := r2Readable(p); err != nil {
		t.Fatalf("FINDING: reopen after hostile details: %v", err)
	}
	info, _ := os.Stat(p)
	t.Logf("log size after 9 hostile details: %d bytes", info.Size())
	if info.Size() > 600_000 {
		t.Errorf("FINDING: 9 hostile entries wrote %d bytes: the bound is not a bound", info.Size())
	}
}

// A caller who supplies detail_truncated in an oversized detail loses it
// silently (it is overwritten), and in a small detail can fake the note.
func TestE10R2_CallerKeyDetailTruncatedIsOverwrittenNotListed(t *testing.T) {
	l, _ := r2Log(t)
	big := strings.Repeat("v", 70_000)
	if err := l.Append(context.Background(), "a", "x", "r", map[string]any{"detail_truncated": "mine", "big": big}); err != nil {
		t.Fatal(err)
	}
	es, _ := l.Query(QueryFilter{})
	note, _ := es[0].Detail["detail_truncated"].(map[string]any)
	if note == nil {
		t.Fatalf("the note is missing: %v", es[0].Detail)
	}
	omitted, _ := note["omitted"].([]any)
	for _, o := range omitted {
		if o == "detail_truncated" {
			return
		}
	}
	t.Logf("INFO: a caller's own detail_truncated key was overwritten and is not in the omitted list: %v", omitted)
}

// Truncated names: two different actors must not look the same, and the
// filter by the full name can't find a cut one (documented here, not a loss
// of the record).
func TestE10R2_CutFieldsKeepDistinctDigests(t *testing.T) {
	l, p := r2Log(t)
	base := strings.Repeat("a", maxFieldBytes+10)
	a, b := base+"1", base+"2"
	_ = l.Append(context.Background(), a, "x", "r", nil)
	_ = l.Append(context.Background(), b, "x", "r", nil)
	es, err := l.Query(QueryFilter{})
	if err != nil || len(es) != 2 {
		t.Fatalf("%v %d", err, len(es))
	}
	if es[0].Actor == es[1].Actor {
		t.Fatalf("FINDING: two different long actors collide after the cut: %.60s", es[0].Actor)
	}
	if err := r2Readable(p); err != nil {
		t.Fatal(err)
	}
	// Short spoof of the cut marker is possible for any caller (no marker is
	// authenticated); recorded as info only.
	spoof := "x…[cut: 99999 bytes, sha256 " + strings.Repeat("0", 64) + "]"
	_ = l.Append(context.Background(), spoof, "x", "r", nil)
	es, _ = l.Query(QueryFilter{Actor: spoof})
	if len(es) != 1 {
		t.Fatalf("a short actor shaped like a cut marker was changed")
	}
}

// A torn or hostile file: the line reader must refuse garbage the way the
// scanner did, never loop, and never accept a line it can't parse.
func TestE10R2_LineReaderOnTornAndHostileFiles(t *testing.T) {
	l, p := r2Log(t)
	for i := 0; i < 3; i++ {
		if err := l.Append(context.Background(), "a", "x", "r", map[string]any{"i": i}); err != nil {
			t.Fatal(err)
		}
	}
	good, _ := os.ReadFile(p)
	cases := map[string][]byte{
		"torn last line (no newline, cut mid-JSON)": good[:len(good)-20],
		"NUL bytes":        append(append([]byte{}, good...), 0, 0, 0, '\n'),
		"CRLF line ends":   []byte(strings.ReplaceAll(string(good), "\n", "\r\n")),
		"a 50 MiB line":    append(append([]byte{}, good...), append([]byte(strings.Repeat("x", 50<<20)), '\n')...),
		"blank lines only": []byte("\n\n\n\r\n"),
	}
	for name, content := range cases {
		path := filepath.Join(t.TempDir(), "a.log")
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		lg, err := NewLog(path, []byte("k"))
		switch name {
		case "CRLF line ends", "blank lines only":
			if err != nil {
				t.Errorf("%s: %v", name, err)
				continue
			}
			if verr := lg.Verify(); verr != nil {
				t.Errorf("%s: verify %v", name, verr)
			}
		default:
			if err == nil {
				t.Errorf("FINDING: %s was opened without an error (a tampered or torn log is accepted)", name)
			}
		}
	}
}

// A tampered entry is still found after a bound was applied, and an entry
// whose detail was truncated can't be edited without detection.
func TestE10R2_TamperStillDetectedOnATruncatedEntry(t *testing.T) {
	l, p := r2Log(t)
	huge := strings.Repeat("v", 100_000)
	_ = l.Append(context.Background(), strings.Repeat("a", 9000), "x", "r", map[string]any{"big": huge, "keep": "small"})
	_ = l.Append(context.Background(), "a", "y", "r", nil)
	if err := l.Verify(); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(p)
	for _, tc := range []struct{ from, to string }{
		{`"keep":"small"`, `"keep":"smalL"`},
		{`"omitted_count":1`, `"omitted_count":0`},
		{`"omitted":["big"]`, `"omitted":[]`},
	} {
		if !strings.Contains(string(data), tc.from) {
			t.Fatalf("test premise: %q not in the file", tc.from)
		}
		path := filepath.Join(t.TempDir(), "t.log")
		_ = os.WriteFile(path, []byte(strings.Replace(string(data), tc.from, tc.to, 1)), 0o600)
		lg, err := NewLog(path, []byte("k"))
		if err != nil {
			t.Fatal(err)
		}
		if lg.Verify() == nil {
			t.Errorf("FINDING: editing %q in a truncated entry isn't detected", tc.from)
		}
	}
}

// The chain verifies the parsed entry, not its bytes: a line edited to carry a
// duplicate key (first one different, last one the original) still verifies,
// while a reader that takes the first duplicate sees other text. Present
// before the bounds; recorded because the brief asks about duplicate keys.
func TestE10R2_DuplicateKeysInALineStillVerify(t *testing.T) {
	l, p := r2Log(t)
	_ = l.Append(context.Background(), "agent", "x", "r", map[string]any{"k": "good"})
	data, _ := os.ReadFile(p)
	edited := strings.Replace(string(data), `"actor":"agent"`, `"actor":"mallory","actor":"agent"`, 1)
	edited = strings.Replace(edited, `"k":"good"`, `"k":"evil","k":"good"`, 1)
	if edited == string(data) {
		t.Fatal("premise: nothing was edited")
	}
	path := filepath.Join(t.TempDir(), "d.log")
	_ = os.WriteFile(path, []byte(edited), 0o600)
	lg, err := NewLog(path, []byte("k"))
	if err != nil {
		t.Fatal(err)
	}
	if lg.Verify() == nil {
		t.Errorf("FINDING: (info, older than the bounds) a log line with duplicate keys (\"actor\":\"mallory\",\"actor\":\"agent\"; \"k\":\"evil\",\"k\":\"good\") still verifies; a tool that reads the first duplicate sees different text")
	}
}

// What a person needs: when a detail is over the bound only because one value
// is huge, a 2 KB sibling (a command line, a path list) is dropped too, though
// the kept budget (32 KB) has room for it. Only its name, and the digest of
// the whole, remain.
func TestE10R2_ModerateValuesSurviveAHugeSibling(t *testing.T) {
	l, _ := r2Log(t)
	cmdText := strings.Repeat("c", 2000)
	if err := l.Append(context.Background(), "a", "x", "r", map[string]any{"command": cmdText, "blob": strings.Repeat("b", 100_000)}); err != nil {
		t.Fatal(err)
	}
	es, _ := l.Query(QueryFilter{})
	if got, _ := es[0].Detail["command"].(string); got != cmdText {
		t.Errorf("FINDING: (info) a 2,000-byte value (\"command\") was dropped from the entry because a sibling value was huge; the kept budget is %d bytes and was used for %d", maxKeptDetail, 0)
	}
}

// Values that encode but don't decode back (a number outside float64, a raw
// JSON fragment) make Append refuse the whole record. For a consequential
// action that is a refusal, never an unreadable log; recorded for the caller
// that passes decoded request values straight into a detail.
func TestE10R2_UndecodableNumbersRefuseRatherThanCorrupt(t *testing.T) {
	l, p := r2Log(t)
	for name, v := range map[string]any{
		"json.Number 1e999":       json.Number("1e999"),
		"json.RawMessage 1e999":   json.RawMessage("1e999"),
		"json.RawMessage deep":    json.RawMessage(strings.Repeat("[", 10001) + strings.Repeat("]", 10001)),
		"json.RawMessage invalid": json.RawMessage("{"),
		"NaN":                     math.NaN(),
		"+Inf":                    math.Inf(1),
	} {
		err := l.Append(context.Background(), "a", "x", "r", map[string]any{"v": v})
		t.Logf("%s: %v", name, err)
		if err == nil {
			if rerr := r2Readable(p); rerr != nil {
				t.Errorf("FINDING: %s was accepted and the log is now unreadable: %v", name, rerr)
			}
		}
	}
	if err := r2Readable(p); err != nil {
		t.Errorf("FINDING: log unreadable after the refusals: %v", err)
	}
	// And the next ordinary append still works with the right sequence number.
	if err := l.Append(context.Background(), "a", "x", "r", nil); err != nil {
		t.Fatal(err)
	}
	if err := r2Readable(p); err != nil {
		t.Fatal(err)
	}
}
