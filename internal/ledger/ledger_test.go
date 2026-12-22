package ledger

import (
	"errors"
	"math/rand"
	"strings"
	"testing"
)

// G-MEM-1: every tool result is an observed entry with its call ID; no
// content is kept; observing tools get no hash.
func TestObserve(t *testing.T) {
	l := New()
	page := strings.Repeat("private page text ", 10)
	e := l.Observe("call-1", "browser_snapshot", page, true)
	if e.Status != Observed || e.ToolCallID != "call-1" || e.Bytes != len(page) || e.SHA256 != "" {
		t.Fatalf("%+v", e)
	}
	if f := l.Observe("call-2", "read_file", page, false); f.SHA256 == "" {
		t.Fatal("a non-observing tool's long result keeps its hash")
	}
	if g := l.Observe("call-3", "read_file", "482913", false); g.SHA256 != "" {
		t.Fatal("a short result must keep no hash")
	}
	for _, x := range l.Entries() {
		if strings.Contains(x.Claim+x.Subject, "private") {
			t.Fatal("content kept in the ledger")
		}
	}
}

// G-MEM-5: a conflicting claim never overwrites; both become uncertain.
func TestConflictsBecomeUncertain(t *testing.T) {
	l := New()
	a := l.Infer("Port", "the API listens on 8080")
	if a.Status != Inferred {
		t.Fatal(a)
	}
	if again := l.Infer("port", "the API listens on 8080"); again.ID != a.ID {
		t.Fatal("the same claim made a new entry")
	}
	b := l.Infer("port ", "the API listens on 9090")
	es := l.Entries()
	if b.Status != Uncertain || es[a.ID-1].Status != Uncertain || es[a.ID-1].Claim != "the API listens on 8080" || b.ConflictsWith != a.ID {
		t.Fatalf("%+v", es)
	}
	if _, err := l.Verify(b.ID, Evidence{Kind: "check", Ref: "go test", Passed: true}); !errors.Is(err, ErrNoEvidence) {
		t.Fatal("a check resolved a conflict a person must see")
	}
	if v, err := l.Verify(b.ID, Evidence{Kind: "person", Ref: "owner", Passed: true}); err != nil || v.Status != Verified {
		t.Fatal(err)
	}
	if !strings.Contains(l.Digest(1000), "[uncertain] port: the API listens on 8080") {
		t.Fatal("the other claim must stay uncertain and shown")
	}
}

// G-MEM-2 (property): over random operation sequences, nothing becomes
// verified without a passing check or a person's confirmation.
func TestNoVerifiedWithoutEvidence(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	kinds := []string{"check", "person", "model", "", "page"}
	for run := 0; run < 300; run++ {
		l := New()
		for step := 0; step < 40; step++ {
			switch r.Intn(4) {
			case 0:
				l.Observe("c", "read_file", strings.Repeat("x", r.Intn(200)), r.Intn(2) == 0)
			case 1:
				l.Infer([]string{"a", "b", "c"}[r.Intn(3)], []string{"x", "y"}[r.Intn(2)])
			default:
				ev := Evidence{Kind: kinds[r.Intn(len(kinds))], Ref: []string{"", "go test", "owner"}[r.Intn(3)], Passed: r.Intn(2) == 0}
				_, _ = l.Verify(1+r.Intn(10), ev)
			}
		}
		for _, e := range l.Entries() {
			if e.Status == Verified {
				ev := e.Evidence
				if ev == nil || !ev.Passed || ev.Ref == "" || (ev.Kind != "check" && ev.Kind != "person") {
					t.Fatalf("run %d: verified without evidence: %+v", run, e)
				}
			}
			if e.Status == Observed && e.Evidence != nil {
				t.Fatalf("an observation was verified: %+v", e)
			}
		}
	}
}

// The digest keeps verified facts first and stays within its size.
func TestDigest(t *testing.T) {
	l := New()
	for i := 0; i < 50; i++ {
		l.Infer("fact"+strings.Repeat("x", i), "inferred thing")
	}
	v := l.Infer("build", "go build passes")
	_, _ = l.Verify(v.ID, Evidence{Kind: "check", Ref: "go build ./...", Passed: true})
	d := l.Digest(300)
	if !strings.Contains(d, "[verified] build: go build passes") || len(d) > 400 || !strings.Contains(d, "more claims not shown") {
		t.Fatalf("digest %q", d)
	}
}
