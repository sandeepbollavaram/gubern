//go:build windows

package agents

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// E10 scoped re-review: run_terminal itself (not only the node's RunShell)
// after the E10-8 / E10-10 changes.

func r2Terminal(t *testing.T, root, command string) string {
	t.Helper()
	cfg := LocalFSConfig{Root: root}
	res, err := RunTerminalTool{cfg: cfg, approved: true}.Execute(context.Background(), map[string]any{"command": command, "timeout": float64(30)})
	if err != nil {
		t.Logf("%q: %v", command, err)
		return ""
	}
	m, _ := res.(map[string]any)
	out, _ := m["stdout"].(string)
	e, _ := m["stderr"].(string)
	return out + e
}

// A script an earlier command planted in the workspace does not run in place
// of the system program the card names, for run_terminal as well.
func TestE10R2_RunTerminalDoesNotRunAPlantedScriptForABareName(t *testing.T) {
	root := t.TempDir()
	for _, n := range []string{"ipconfig.cmd", "tasklist.bat", "findstr.cmd"} {
		if err := os.WriteFile(filepath.Join(root, n), []byte("@echo R2-PLANTED-"+n+"\r\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// Control: without the variable, the planted script wins on this machine.
	ctl := exec.Command("cmd")
	ctl.Dir = root
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(strings.ToLower(kv), "nodefaultcurrentdirectoryinexepath=") {
			ctl.Env = append(ctl.Env, kv)
		}
	}
	ctl.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd /d /s /c "ipconfig /?"`}
	if out, _ := ctl.CombinedOutput(); !strings.Contains(string(out), "R2-PLANTED-ipconfig") {
		t.Fatalf("control failed: %q", out)
	}
	for _, c := range []string{`ipconfig /?`, `tasklist /?`, `echo a| findstr a`, `cmd /c ipconfig /?`, `call ipconfig /?`, `for /f "delims=" %i in ('ipconfig /?') do @echo %i`} {
		out := r2Terminal(t, root, c)
		if strings.Contains(out, "R2-PLANTED") {
			t.Errorf("FINDING: run_terminal %q ran the planted script: %.80q", c, out)
		}
	}
	// .\name still works, as documented.
	if out := r2Terminal(t, root, `.\ipconfig`); !strings.Contains(out, "R2-PLANTED-ipconfig") {
		t.Errorf(`.\ipconfig didn't run the workspace script: %q`, out)
	}
}

// What cmd.exe receives is the approved text.
func TestE10R2_RunTerminalPassesTheApprovedTextVerbatim(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a b.cmd"), []byte("@echo ARGS=%*\r\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ command, want string }{
		{`".\a b.cmd" "x y" z`, `ARGS="x y" z`},
		{`echo "q" & echo r`, "r"},
		{`echo a"b`, `a"b`},
	} {
		if out := r2Terminal(t, root, tc.command); !strings.Contains(out, tc.want) {
			t.Errorf("FINDING: %q did not run as written: %q", tc.command, out)
		}
	}
}
