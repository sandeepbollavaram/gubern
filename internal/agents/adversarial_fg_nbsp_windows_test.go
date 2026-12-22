//go:build windows

package agents

// Final security gate: evidence for FG-F8-1 on Windows. A command that differs
// from a grant's exact command only by a trailing NBSP (which TrimSpace
// removes before the grant check) runs a different file through cmd.exe.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/sandbox"
)

func TestFG_F8_TrailingNBSPChangesWhatRuns(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "build.txt"), []byte("GOOD"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "build.txt "), []byte("PLANTED"), 0o600); err != nil {
		t.Skipf("this filesystem refuses an NBSP in a name: %v", err)
	}
	out, _, _, err := RunShell(context.Background(), "type build.txt ", dir, 20*time.Second, nil, sandbox.Policy{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "PLANTED") {
		t.Errorf("FINDING: %q (which an L3/L4 grant for %q permits after TrimSpace) ran the file %q, not the pre-authorized one: output %q", "type build.txt ", "type build.txt", "build.txt ", strings.TrimSpace(out))
	} else {
		t.Logf("cmd.exe treated the NBSP as a separator: output %q", strings.TrimSpace(out))
	}
}
