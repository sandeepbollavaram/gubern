//go:build windows

package agents

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// E10-8 for run_terminal (owner decision 2026-12-14): an approved command
// that names a program runs that program, not a script a run left in the
// working folder under its name. Named with its folder, the script runs.
func TestRunTerminal_PlantedScriptDoesNotShadowAProgram(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "hostname.cmd"), []byte("@echo PLANTED-RAN\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tool := RunTerminalTool{cfg: LocalFSConfig{Root: dir}, approved: true}
	run := func(command string) string {
		t.Helper()
		out, err := tool.Execute(context.Background(), map[string]any{"command": command})
		if err != nil {
			t.Fatalf("%s: %v", command, err)
		}
		m := out.(map[string]any)
		return m["stdout"].(string) + m["stderr"].(string)
	}
	if got := run("hostname"); strings.Contains(got, "PLANTED-RAN") {
		t.Fatalf("an approved `hostname` ran the planted script: %q", got)
	}
	if got := run(`.\hostname.cmd`); !strings.Contains(got, "PLANTED-RAN") {
		t.Fatalf("the script named with its folder didn't run: %q", got)
	}
}
