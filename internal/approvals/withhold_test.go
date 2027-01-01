package approvals

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Owner decision 2026-11-17 (doc 38 §13.14): an approval card that shows
// typed values or page content is kept only while a person needs it; once
// settled, the store keeps the record description, the action hash and the
// decision.

const typedCanary = "typed-otp-640218"

func browserReq() CreateRequest {
	return CreateRequest{SessionID: "s1", Risk: "exec", RecordDescription: "type 16 characters into the field on https://bank.test (action ba_1)",
		Action: Action{Tool: "browser_type", Params: map[string]any{"bound": `{"text":"` + typedCanary + `"}`},
			Description: `type "` + typedCanary + `" into the focused field on https://bank.test`,
			Preview:     "Field: Code\nText: " + typedCanary}}
}

func fileHolds(t *testing.T, path, needle string) bool {
	t.Helper()
	for _, p := range []string{path, path + "-wal"} {
		if b, err := os.ReadFile(p); err == nil && bytes.Contains(b, []byte(needle)) {
			return true
		}
	}
	return false
}

func checkWithheld(t *testing.T, a Approval, hash string) {
	t.Helper()
	if strings.Contains(a.Description+a.Command+a.Preview, typedCanary) {
		t.Fatalf("settled approval keeps its card: %+v", a)
	}
	if a.Description != browserReq().RecordDescription || a.ActionHash != hash || a.Command != "" ||
		!strings.HasPrefix(a.Preview, withheldPreview) {
		t.Fatalf("settled approval %+v", a)
	}
}

func TestWithhold_EveryFinalStatus(t *testing.T) {
	ctx := context.Background()
	for _, end := range []string{"approve", "reject", "cancel", "expire"} {
		t.Run(end, func(t *testing.T) {
			s, path := open(t, Options{})
			a, err := s.Create(ctx, browserReq())
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(a.Preview, typedCanary) || !fileHolds(t, path, typedCanary) {
				t.Fatal("control failed: a pending card must show (and store) what will be typed")
			}
			switch end {
			case "approve", "reject":
				_, err = s.Decide(ctx, a.ID, Decision{Approve: end == "approve", ActionHash: a.ActionHash, Decider: Decider{PrincipalID: "p", Channel: "api"}})
			case "cancel":
				s.Cancel(a.ID, "superseded")
			case "expire":
				s.now = func() time.Time { return time.Now().Add(2 * DefaultTTL) }
				_, err = s.expire(ctx, a.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.Get(a.ID)
			if err != nil {
				t.Fatal(err)
			}
			checkWithheld(t, got, a.ActionHash)
			if fileHolds(t, path, typedCanary) {
				t.Error("the typed value is still in the store's files")
			}
		})
	}
}

// Withholding never weakens the binding: the approved action is consumed
// once by hash, and a resumed run reuses it by hash.
func TestWithhold_BindingStillWorks(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t, Options{})
	a, _ := s.Create(ctx, browserReq())
	if _, err := s.Decide(ctx, a.ID, Decision{Approve: true, ActionHash: HashAction(browserReq().Action), Decider: Decider{PrincipalID: "p", Channel: "api"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Consume(ctx, a.ID, "run-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Consume(ctx, a.ID, "run-2"); err == nil {
		t.Fatal("consumed twice")
	}
	b, _ := s.Create(ctx, browserReq())
	_, _ = s.Decide(ctx, b.ID, Decision{Approve: true, ActionHash: b.ActionHash, Decider: Decider{PrincipalID: "p", Channel: "api"}})
	if got, err := s.Reuse(ctx, "s1", HashAction(browserReq().Action), "run-3"); err != nil || got.ID != b.ID {
		t.Fatalf("reuse by hash after withholding: %v %+v", err, got)
	}
}

// Other tools' cards (a command, a diff) are what the agent proposed: kept.
func TestWithhold_OtherToolsKeepTheirCard(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t, Options{})
	a, _ := s.Create(ctx, req("rm -rf build"))
	_, _ = s.Decide(ctx, a.ID, Decision{Approve: true, ActionHash: a.ActionHash, Decider: Decider{PrincipalID: "p", Channel: "api"}})
	got, _ := s.Get(a.ID)
	if got.Command != a.Command || got.Description != a.Description || got.Preview != a.Preview {
		t.Fatalf("a non-browser card changed: %+v", got)
	}
}

// Approvals settled by an earlier version (schema v4, no record
// description) are withheld when the store opens; pending ones keep their
// card; a second open changes nothing.
func TestWithhold_EarlierStoreOnOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approvals.db")
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	for v := 0; v < 4; v++ {
		if _, err := db.Exec(migrations[v]); err != nil {
			t.Fatal(err)
		}
	}
	_, _ = db.Exec(`PRAGMA user_version = 4`)
	ins := `INSERT INTO approvals (id, session_id, tool, description, command, preview, action_hash, status, created_at, expires_at) VALUES (?,?,?,?,?,?,?,?,?,?)`
	far := time.Now().Add(time.Hour).UnixMilli()
	_, _ = db.Exec(ins, "old", "s1", "browser_type", "type \""+typedCanary+"\"", "", "Text: "+typedCanary, "h-old", "approved", 1, 2)
	_, _ = db.Exec(ins, "cmd", "s1", "run_command", "run make", "make", "", "h-cmd", "approved", 1, 2)
	_, _ = db.Exec(ins, "live", "s2", "browser_click", "click Pay", "", "Target: Pay", "h-live", "pending", 1, far)
	_ = db.Close()

	s, _, err := Open(path, Options{Clustered: true, Authorizer: allowAll}) // clustered: pending rows aren't cancelled
	if err != nil {
		t.Fatal(err)
	}
	old, _ := s.Get("old")
	if old.Description != "browser_type (details withheld from the record)" || old.ActionHash != "h-old" || strings.Contains(old.Preview, typedCanary) {
		t.Fatalf("earlier settled approval %+v", old)
	}
	if cmd, _ := s.Get("cmd"); cmd.Command != "make" || cmd.Description != "run make" {
		t.Fatalf("non-browser approval changed: %+v", cmd)
	}
	if live, _ := s.Get("live"); live.Preview != "Target: Pay" {
		t.Fatalf("a pending card was withheld before its decision: %+v", live)
	}
	_ = s.Close()
	if fileHolds(t, path, typedCanary) {
		t.Error("the earlier typed value is still in the store's files")
	}
	s, _, err = Open(path, Options{Clustered: true, Authorizer: allowAll})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if again, _ := s.Get("old"); again.Preview != old.Preview || again.Description != old.Description {
		t.Fatalf("not idempotent: %+v vs %+v", again, old)
	}
}

func TestWithhold_MarkerLength(t *testing.T) {
	if len(withheldPreview) != 30 || !strings.Contains(withholdSettled, "substr(preview, 1, 30)") {
		t.Fatal("withholdSettled's substr length must match withheldPreview")
	}
}

// A snapshot (cluster catch-up) from an earlier node applies the same rule.
func TestWithhold_Restore(t *testing.T) {
	ctx := context.Background()
	src, _ := open(t, Options{})
	a, _ := src.Create(ctx, browserReq())
	// An earlier version's snapshot: settled, card still there.
	_, _ = src.db.Exec(`UPDATE approvals SET status = 'approved', record_description = '' WHERE id = ?`, a.ID)
	var buf bytes.Buffer
	if err := src.Snapshot(&buf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), typedCanary) {
		t.Fatal("control failed")
	}
	dst, _ := open(t, Options{})
	if err := dst.Restore(&buf); err != nil {
		t.Fatal(err)
	}
	got, _ := dst.Get(a.ID)
	if strings.Contains(got.Description+got.Preview, typedCanary) || got.ActionHash != a.ActionHash {
		t.Fatalf("restored %+v", got)
	}
}
