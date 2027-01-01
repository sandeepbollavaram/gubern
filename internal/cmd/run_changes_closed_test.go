package cmd

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agents"
	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/audit"
)

// An approval to restore a run's files is worth nothing once the workspace
// was removed: nothing is written there, and the refusal is on record.
func TestRestoreInARemovedWorkspace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	log, err := audit.NewLog(path, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	b := runChangesBackend{approvals: rr12Service(t), audit: log, log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		open: func(d string) error {
			if d != dir {
				t.Errorf("asked about %s", d)
			}
			return agents.ErrWorkspaceClosed
		}}
	b.restore(approvals.Approval{ID: "a1", DecidedBy: "owner"}, dir, "run-closed", 1, "c0ffee", []string{"a.txt"})
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(raw); !strings.Contains(s, "run.restore_refused") || strings.Contains(s, "run.restore.intent") || strings.Contains(s, "run.restored") {
		t.Errorf("audit: %s", s)
	}
}
