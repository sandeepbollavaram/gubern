package audit

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func boundsLog(t *testing.T) (*Log, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "audit.log")
	l, err := NewLog(p, []byte("k"))
	if err != nil {
		t.Fatal(err)
	}
	return l, p
}

// reopenAndVerify is what a server start does: open the file, then verify the chain.
func reopenAndVerify(t *testing.T, p string) {
	t.Helper()
	l, err := NewLog(p, []byte("k"))
	if err != nil {
		t.Fatalf("reopening: %v", err)
	}
	if err := l.Verify(); err != nil {
		t.Fatalf("verifying: %v", err)
	}
}

// Found by the E10 review (E10-1): any text a request can put into a record
// must leave a readable, verifiable log, and the record is still written.
func TestAppend_HugeAndHostileTextStaysReadable(t *testing.T) {
	huge := strings.Repeat("<", 900_000) // six bytes each once escaped
	l, p := boundsLog(t)
	detail := map[string]any{"description": huge, "status": "ok", "nested": map[string]any{"path": huge}}
	for _, c := range []struct{ actor, action, resource string }{
		{"a", "x.intent", huge},
		{huge, "x.intent", "r"},
		{"a", huge, "r"},
		{"a", "x.intent", "bad-\xff\xfe-utf8"},
		{"\xc3", "x\x80", strings.Repeat("é", maxFieldBytes)},
	} {
		if err := l.Append(context.Background(), c.actor, c.action, c.resource, detail); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Append(context.Background(), "a", "x.after", "r", nil); err != nil {
		t.Fatal(err)
	}
	if err := l.Verify(); err != nil {
		t.Fatalf("verify: %v", err)
	}
	reopenAndVerify(t, p)
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if len(line) > 200<<10 {
			t.Errorf("entry %d is %d bytes", i+1, len(line))
		}
		var e Entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("entry %d: %v", i+1, err)
		}
		if !utf8.ValidString(e.Resource) {
			t.Errorf("entry %d: invalid text", i+1)
		}
		if i == 0 {
			if !strings.Contains(e.Resource, "sha256 ") || e.Detail["status"] != "ok" || e.Detail["detail_truncated"] == nil || e.Detail["description"] != nil {
				t.Errorf("the cut record doesn't say what it cut: resource %.80q detail keys %v", e.Resource, len(e.Detail))
			}
		}
	}
	if detail["description"] != huge || len(detail) != 3 {
		t.Error("the caller's map was changed")
	}
}

// A log that already holds an entry longer than the old 1 MiB reader limit
// opens, verifies and takes new entries.
func TestNewLog_ReadsALongEntryWrittenEarlier(t *testing.T) {
	l, p := boundsLog(t)
	if err := l.Append(context.Background(), "a", "x.first", "r", nil); err != nil {
		t.Fatal(err)
	}
	// Written as the earlier code did: signed correctly, with no bound.
	l.mu.Lock()
	e := Entry{Seq: l.lastSeq + 1, Timestamp: time.Now().UTC(), Actor: "a", Action: "x.long", Resource: strings.Repeat("z", 3<<20), V: hashVersion}
	hash, err := l.entryHash(l.lastHash, e)
	if err != nil {
		t.Fatal(err)
	}
	e.Hash = hash
	line, _ := json.Marshal(e)
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write(append(line, '\n'))
	_ = f.Close()
	l.mu.Unlock()
	reopenAndVerify(t, p)
	again, err := NewLog(p, []byte("k"))
	if err != nil {
		t.Fatal(err)
	}
	if err := again.Append(context.Background(), "a", "x.next", "r", nil); err != nil {
		t.Fatal(err)
	}
	reopenAndVerify(t, p)
}
