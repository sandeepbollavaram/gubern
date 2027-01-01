//go:build windows

package sandbox

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// The helper: inside the sandbox, hold a folder open with write access.
func init() {
	dir := os.Getenv("P05_HOLD")
	if dir == "" {
		return
	}
	p, _ := windows.UTF16PtrFromString(dir)
	_, err := windows.CreateFile(p, windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	fmt.Println("held", err)
	time.Sleep(40 * time.Second)
	os.Exit(0)
}

// A command that is itself running in the sandbox blocks the removal of its
// workspace's permission, and (through the shared home) every other workspace.
func TestP05_SandboxedCommandBlocksRemovalAndOthers(t *testing.T) {
	f := newGrantFixture(t)
	sb := f.helperSandbox(t)
	other := newGrantFixture(t)
	// As the product lays them out: a home per workspace under one folder.
	shared := Limits{Home: f.p.Home}
	f.p.Home = shared.ForWorkspace(f.p.Writable).Home
	other.p.Home = shared.ForWorkspace(other.p.Writable).Home
	for _, what := range []string{"home", "workspace"} {
		dir := f.p.Writable
		if what == "home" {
			dir = f.p.Home
			f.box.AdmitWorkspace(f.p.Writable)
		}
		cmd := exec.Command(f.program + `\grant-test.exe`)
		cmd.Env = append(os.Environ(), "P05_HOLD="+dir)
		cmd.Dir = f.p.Dir
		proc, err := sb.Prepare(cmd, f.p)
		if err != nil {
			t.Fatal(err)
		}
		out, _ := cmd.StdoutPipe()
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		if err := proc.Started(cmd); err != nil {
			t.Fatal(err)
		}
		line, _ := bufio.NewReader(out).ReadString('\n')
		t.Logf("%s: sandboxed helper says %q", what, line)
		if what == "workspace" {
			if err := f.box.RetireWorkspace(f.p.Writable); err != nil {
				t.Errorf("FINDING: a running sandboxed command stops its workspace's removal: %v", err)
			}
		} else if err := other.prepare(); err != nil {
			t.Errorf("FINDING: a running command that holds the shared home stops another workspace's commands: %v", err)
		}
		proc.Kill()
		_ = cmd.Wait()
		proc.Close()
	}
}
