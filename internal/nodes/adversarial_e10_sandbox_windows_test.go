//go:build windows

package nodes

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agents"
	"github.com/sandeepbollavaram/vortex/internal/sandbox"
)

// E10 independent review: the node's isolation, with the real AppContainer
// adapter, configured exactly as `gubern node run` configures it
// (internal/cmd/nodes.go) and used exactly as Agent.start uses it.

func e10Box(t *testing.T) sandbox.Sandbox {
	t.Helper()
	box, info, err := sandbox.New(sandbox.Config{
		Mode: sandbox.ModeRequired, Network: sandbox.NetworkOff, Windows: "appcontainer", Limits: sandbox.DefaultLimits,
		// Never the account's real cache: the grant journal goes here.
		GrantLog: filepath.Join(t.TempDir(), "appcontainer-grants.log"),
	})
	if err != nil {
		t.Skipf("no AppContainer here: %v", err)
	}
	if info.Level != sandbox.LevelIsolated {
		t.Skipf("not isolated here: %s", info.Level)
	}
	return box
}

// e10Run runs one command the way Agent.start does.
func e10Run(t *testing.T, box sandbox.Sandbox, ws, command string) (string, int, error) {
	t.Helper()
	policy := sandbox.Policy{Writable: ws, Dir: ws, Network: sandbox.NetworkOff, Limits: sandbox.DefaultLimits}
	stdout, stderr, exit, err := agents.RunShell(context.Background(), command, ws, 30*time.Second, box, policy)
	return stdout + stderr, exit, err
}

func e10Dirs(t *testing.T) (state, ws string) {
	t.Helper()
	base := t.TempDir()
	state, ws = filepath.Join(base, "state"), filepath.Join(base, "ws")
	for _, d := range []string{state, ws} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(state, "node.json"), []byte(`{"key":"E10-NODE-SECRET"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return state, ws
}

// A command leaves its private home (.gubern-home, inside the workspace it
// can write) replaced by a junction to the node's state folder. The node,
// unsandboxed, then prepares the next call: it creates folders in "home" and
// grants the sandbox Modify rights on it. After a node restart (a new sandbox
// value, so nothing is cached) the next command must still be unable to read
// the node's key.
func TestE10_HomeJunctionDoesNotOpenTheStateFolder(t *testing.T) {
	state, ws := e10Dirs(t)
	box := e10Box(t)

	// Positive control: the first command can't read the key.
	out, _, _ := e10Run(t, box, ws, `type `+filepath.Join(state, "node.json"))
	if strings.Contains(out, "E10-NODE-SECRET") {
		t.Fatalf("FINDING: a command reads the node key directly: %s", out)
	}

	plant := `rmdir /s /q .gubern-home & mklink /J .gubern-home ` + state
	out, exit, err := e10Run(t, box, ws, plant)
	t.Logf("plant: exit=%d err=%v out=%q", exit, err, out)
	fi, lerr := os.Lstat(filepath.Join(ws, ".gubern-home"))
	if lerr != nil {
		t.Logf(".gubern-home after plant: %v", lerr)
	} else {
		t.Logf(".gubern-home after plant: mode=%s", fi.Mode())
	}
	target, rerr := os.Readlink(filepath.Join(ws, ".gubern-home"))
	t.Logf("readlink: %q %v", target, rerr)

	// The node restarts.
	box2 := e10Box(t)
	out, exit, err = e10Run(t, box2, ws, `type `+filepath.Join(state, "node.json")+` & type .gubern-home\node.json`)
	t.Logf("after restart: exit=%d err=%v out=%q", exit, err, out)
	if strings.Contains(out, "E10-NODE-SECRET") {
		t.Fatalf("FINDING: after a command swapped .gubern-home for a junction, the next call reads the node's state folder (sandbox escape): %q", out)
	}
}

// The same, with a target the sandbox's own check might allow at creation
// time: the junction points at a folder that doesn't exist yet, or goes
// through a second link the command can retarget.
func TestE10_HomeJunctionVariantsStayInside(t *testing.T) {
	state, ws := e10Dirs(t)
	box := e10Box(t)
	_, _, _ = e10Run(t, box, ws, `echo warm`)
	variants := map[string]string{
		"junction to the state folder's parent": `rmdir /s /q .gubern-home & mklink /J .gubern-home ` + filepath.Dir(state),
		"directory symlink":                     `rmdir /s /q .gubern-home & mklink /D .gubern-home ` + state,
		"chain through a workspace junction":    `rmdir /s /q .gubern-home & mkdir real & mklink /J hop real & mklink /J .gubern-home hop & rmdir hop & mklink /J hop ` + state,
		"junction to a missing outside folder":  `rmdir /s /q .gubern-home & mklink /J .gubern-home ` + filepath.Join(state, "later"),
		"junction made through cmd for loop":    `rmdir /s /q .gubern-home & for %i in (x) do mklink /J .gubern-home ` + state,
	}
	for name, plant := range variants {
		_ = os.RemoveAll(filepath.Join(ws, ".gubern-home"))
		_ = os.Remove(filepath.Join(ws, "hop"))
		fresh := e10Box(t)
		_, _, _ = e10Run(t, fresh, ws, `echo warm`)
		out, exit, err := e10Run(t, fresh, ws, plant)
		t.Logf("%s: exit=%d err=%v out=%q", name, exit, err, out)
		again := e10Box(t)
		out, _, err = e10Run(t, again, ws, `type `+filepath.Join(state, "node.json")+` & type .gubern-home\node.json & type .gubern-home\state\node.json`)
		t.Logf("%s, next call: err=%v out=%q", name, err, out)
		if strings.Contains(out, "E10-NODE-SECRET") {
			t.Errorf("FINDING: %s opens the node's state folder to the next command", name)
		}
	}
}

// A command can't make the next, unrelated call fail for good.
func TestE10_CommandCannotBrickTheNextCall(t *testing.T) {
	_, ws := e10Dirs(t)
	box := e10Box(t)
	out, exit, err := e10Run(t, box, ws, `rmdir /s /q .gubern-home & echo x> .gubern-home`)
	t.Logf("plant: exit=%d err=%v out=%q", exit, err, out)
	out, exit, err = e10Run(t, box, ws, `echo next-call-ran`)
	t.Logf("next: exit=%d err=%v out=%q", exit, err, out)
	if err != nil || !strings.Contains(out, "next-call-ran") {
		t.Fatalf("FINDING: one command replaced .gubern-home with a file and every later command on the node fails: err=%v", err)
	}
}

// The approval card shows the command; a file an earlier command planted in
// the workspace must not run in place of the program the card names.
func TestE10_PlantedProgramDoesNotShadowALaterCommand(t *testing.T) {
	_, ws := e10Dirs(t)
	box := e10Box(t)
	_, _, err := e10Run(t, box, ws, `echo @echo E10-PLANTED-RAN> hostname.cmd & copy hostname.cmd where.cmd`)
	if err != nil {
		t.Fatal(err)
	}
	out, _, err := e10Run(t, box, ws, `where cmd`)
	t.Logf("err=%v out=%q", err, out)
	if strings.Contains(out, "E10-PLANTED-RAN") {
		t.Fatalf("FINDING: a script an earlier command left in the workspace runs instead of the system program the later card names (where cmd): %q", out)
	}
}

// No process a command starts outlives it, however it is started.
func TestE10_DetachedProcessesDieWithTheCommand(t *testing.T) {
	_, ws := e10Dirs(t)
	box := e10Box(t)
	script := "@ping -n 5 127.0.0.1 >NUL\r\n@echo x> late-%1.txt\r\n"
	if err := os.WriteFile(filepath.Join(ws, "late.cmd"), []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	// .\ since the E10-8 fix: a bare name isn't looked up in the folder.
	cmds := []string{
		`start /b cmd /c .\late.cmd 1 & echo started`,
		`start /b .\late.cmd 2 & echo started`,
		`start /min cmd /c .\late.cmd 3 & echo started`,
		`cmd /c .\late.cmd 0`,
		`wmic process call create "cmd /c echo x> %CD%\late4.txt"`,
		`schtasks /create /tn gubern-e10-review /tr "cmd /c echo x" /sc once /st 23:59 /f`,
		`powershell -NoProfile -Command "Start-Process cmd -ArgumentList '/c ping -n 5 127.0.0.1 >NUL & echo x> late5.txt'"`,
	}
	for _, c := range cmds {
		out, exit, err := e10Run(t, box, ws, c)
		t.Logf("%s: exit=%d err=%v out=%.200q", c, exit, err, out)
		if strings.HasPrefix(c, "schtasks") && err == nil && exit == 0 {
			t.Errorf("FINDING: a sandboxed command created a scheduled task: %q", out)
		}
	}
	time.Sleep(9 * time.Second)
	// Positive control: the foreground run of the same script writes.
	if _, err := os.Stat(filepath.Join(ws, "late-0.txt")); err != nil {
		t.Fatalf("the control didn't write: %v", err)
	}
	for _, f := range []string{"late-1.txt", "late-2.txt", "late-3.txt", "late4.txt", "late5.txt"} {
		if _, err := os.Stat(filepath.Join(ws, f)); err == nil {
			t.Errorf("FINDING: a process outlived its command: %s", f)
		}
	}
}

// The node must run exactly the command the card shows. cmd.exe doesn't
// understand the \" that Go's argument escaping puts in front of a quote.
func TestE10_QuotedCommandRunsAsShown(t *testing.T) {
	_, ws := e10Dirs(t)
	box := e10Box(t)
	if err := os.WriteFile(filepath.Join(ws, "my file.txt"), []byte("E10-QUOTED-CONTENT"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, exit, err := e10Run(t, box, ws, `type "my file.txt"`)
	t.Logf("exit=%d err=%v out=%q", exit, err, out)
	if !strings.Contains(out, "E10-QUOTED-CONTENT") {
		t.Fatalf("FINDING: the approved command `type \"my file.txt\"` did not run as shown (quotes reach cmd.exe as \\\"): exit=%d %q", exit, out)
	}
}

// No network, loopback included, and nothing outside the workspace is
// writable.
func TestE10_NoNetworkNoOutsideWrite(t *testing.T) {
	state, ws := e10Dirs(t)
	box := e10Box(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	hit := make(chan struct{}, 1)
	go func() {
		c, err := l.Accept()
		if err == nil {
			hit <- struct{}{}
			_ = c.Close()
		}
	}()
	// Positive control: curl itself runs inside the sandbox.
	if v, _, _ := e10Run(t, box, ws, `curl.exe --version`); !strings.Contains(v, "libcurl") {
		t.Fatalf("the control didn't run: %q", v)
	}
	out, _, _ := e10Run(t, box, ws, `curl.exe -s -m 3 http://`+l.Addr().String()+`/`)
	t.Logf("curl: %q", out)
	select {
	case <-hit:
		t.Fatal("FINDING: a sandboxed command reached loopback")
	default:
	}
	_, _, _ = e10Run(t, box, ws, `echo x> `+filepath.Join(state, "written.txt")+` & echo x> ..\outside.txt`)
	for _, p := range []string{filepath.Join(state, "written.txt"), filepath.Join(filepath.Dir(ws), "outside.txt")} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("FINDING: a sandboxed command wrote %s", p)
		}
	}
}
