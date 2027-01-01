package cmd

// Ninth E3 core security review (2026-11-28): decision D19 (audit
// fail-closed) on the effect that runs after an approval, outside the API
// handler. A test that shows a real problem FAILS with a message starting
// "FINDING:"; a test that confirms a property passes.

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agents"
	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/audit"
	"github.com/sandeepbollavaram/vortex/internal/connectors"
)

func e3r9BrokenAudit(t *testing.T) *audit.Log {
	t.Helper()
	path := filepath.Join(t.TempDir(), "audit.log")
	al, err := audit.NewLog(path, []byte("disposable-test-audit-key-e3r9"))
	if err != nil {
		t.Fatal(err)
	}
	if err := al.Append(context.Background(), "test", "setup", "x", nil); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o644) })
	if err := al.Append(context.Background(), "test", "probe", "x", nil); err == nil {
		t.Skip("this platform still lets the process write a read-only file")
	}
	return al
}

// POST /api/mcp/connectors/{id}/enable creates an approval; on approval,
// finishEnable sets Enabled and connects the server, recording
// "mcp.enabled" best-effort (b.record logs and continues). Adding a
// connector needs an intent (R2-5), but the step that actually widens
// what agents can reach, enabling it, runs with the audit log down.
func TestE3R9_D19_MCPEnableAfterApprovalRunsWithAuditDown(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		http.Error(w, "no", http.StatusTeapot)
	}))
	defer srv.Close()
	svc := rr12Service(t)
	store := connectors.NewStore(filepath.Join(t.TempDir(), "connectors.json"))
	c, err := store.Add(connectors.Connector{ID: "web", Name: "web", Transport: "http", URL: srv.URL + "/mcp", Local: true})
	if err != nil {
		t.Skipf("control: the store refused the connector: %v", err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr := connectors.New(connectors.Config{Store: store, Log: log, ConnectTimeout: 3 * time.Second})
	b := &connectorsBackend{store: store, mgr: mgr, approvals: svc, audit: e3r9BrokenAudit(t), log: log}
	id, err := b.PrepareEnable(context.Background(), c.ID, "mcp-enable-e3r9", "owner")
	if err != nil {
		t.Fatal(err)
	}
	a, err := svc.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Decide(context.Background(), id, approvals.Decision{Approve: true, ActionHash: a.ActionHash,
		Decider: approvals.Decider{PrincipalID: "owner", Channel: "dashboard"}}); err != nil {
		t.Fatalf("decide: %v", err)
	}
	deadline := time.Now().Add(8 * time.Second)
	enabled := false
	for time.Now().Before(deadline) {
		if cur, err := store.Get(c.ID); err == nil && cur.Enabled && hits.Load() > 0 {
			enabled = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if enabled {
		t.Errorf("FINDING: an approved MCP connector was enabled (stored Enabled=true) and Gubern connected to it (%d request(s)) "+
			"while the audit log could not be written: finishEnable records \"mcp.enabled\" best-effort and goes on (D19)", hits.Load())
	}
}

// POST /api/runs/{id}/restore creates an approval; on approval the
// backend's goroutine restores the files (overwriting and removing what
// the run wrote) and only then appends "run.restored", best-effort. No
// intent is written first, so the restore runs with the audit log down.
func TestE3R9_D19_RunRestoreAfterApprovalRunsWithAuditDown(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	ws := t.TempDir()
	for _, args := range [][]string{{"init", "-q", "."}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "init"}} {
		if out, err := exec.Command("git", append([]string{"-C", ws}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	ctx := context.Background()
	f := filepath.Join(ws, "a.txt")
	_ = os.WriteFile(f, []byte("original\n"), 0o600)
	cp := agents.NewGitCheckpointer(ctx, ws, "run-e3r9")
	if cp == nil {
		t.Fatal("control: not checkpointable")
	}
	if _, err := cp.Snapshot(ctx, "step one"); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(f, []byte("changed by the run\n"), 0o600)
	if _, err := cp.Snapshot(ctx, "step two"); err != nil {
		t.Fatal(err)
	}
	cps, err := agents.ListGitCheckpoints(ctx, ws, "run-e3r9")
	if err != nil || len(cps) < 2 {
		t.Fatalf("control: checkpoints %v %v", cps, err)
	}
	svc := rr12Service(t)
	b := runChangesBackend{approvals: svc, audit: e3r9BrokenAudit(t), log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	id, list, err := b.PrepareRestore(ctx, ws, "run-e3r9", "s-e3r9", cps[0].Step, "", nil)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	a, _ := svc.Get(id)
	if _, err := svc.Decide(ctx, id, approvals.Decision{Approve: true, ActionHash: a.ActionHash,
		Decider: approvals.Decider{PrincipalID: "owner", Channel: "dashboard"}}); err != nil {
		t.Fatalf("decide: %v", err)
	}
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if b, _ := os.ReadFile(f); string(b) == "original\n" {
			t.Errorf("FINDING: an approved checkpoint restore rewrote %v in the workspace while the audit log could not be "+
				"written: runChangesBackend.PrepareRestore's goroutine writes \"run.restored\" after the restore, best-effort, "+
				"with no intent first (D19)", list)
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}
