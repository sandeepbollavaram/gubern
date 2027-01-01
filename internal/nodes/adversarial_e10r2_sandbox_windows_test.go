//go:build windows

package nodes

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agents"
	"github.com/sandeepbollavaram/vortex/internal/sandbox"
)

// E10 scoped re-review: the sandbox's per-call home reset, a program planted
// in the working folder, and the shell command line. Uses the real
// AppContainer adapter, configured as `gubern node run` does.

func r2NodeBox(t *testing.T) sandbox.Sandbox {
	t.Helper()
	box, info, err := sandbox.New(sandbox.Config{
		Mode: sandbox.ModeRequired, Network: sandbox.NetworkOff, Windows: "appcontainer", Limits: sandbox.DefaultLimits,
		GrantLog: filepath.Join(t.TempDir(), "grants.log"),
	})
	if err != nil || info.Level != sandbox.LevelIsolated {
		t.Skipf("no AppContainer here: %v", err)
	}
	return box
}

func r2Run(box sandbox.Sandbox, ws, command string, timeout time.Duration) (string, int, error) {
	policy := sandbox.Policy{Writable: ws, Dir: ws, Network: sandbox.NetworkOff, Limits: sandbox.DefaultLimits}
	o, e, exit, err := agents.RunShell(context.Background(), command, ws, timeout, box, policy)
	return o + e, exit, err
}

// r2Aces lists dir's access entries, one per element.
func r2Aces(t *testing.T, dir string) []string {
	t.Helper()
	out, err := exec.Command("icacls", dir).CombinedOutput()
	if err != nil {
		t.Fatalf("icacls %s: %v %s", dir, err, out)
	}
	var aces []string
	for _, l := range strings.Split(strings.ReplaceAll(string(out), "\r", ""), "\n") {
		l = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(l), dir))
		if l == "" || strings.HasPrefix(l, "Successfully processed") {
			continue
		}
		aces = append(aces, l)
	}
	sort.Strings(aces)
	return aces
}

// r2Changed reports whether dir's access list differs from a sibling that
// nothing touched (entries inherited from the parent are then the same).
func r2Changed(t *testing.T, dir string) bool {
	t.Helper()
	ctl := filepath.Join(filepath.Dir(dir), "control-"+filepath.Base(dir))
	if err := os.MkdirAll(ctl, 0o700); err != nil {
		t.Fatal(err)
	}
	return strings.Join(r2Aces(t, dir), "|") != strings.Join(r2Aces(t, ctl), "|")
}

// Up to four commands run at once in one workspace. One keeps replacing
// .gubern-home (which sits inside the workspace it can write) with a junction
// to a folder outside while later calls are prepared: the node, unsandboxed,
// removes and creates folders at home\tmp and grants the sandbox rights on
// home. None of that may touch anything outside the workspace.
func TestE10R2_HomeSwapRaceTouchesNothingOutsideTheWorkspace(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "ws")
	keep, empty := filepath.Join(base, "keep"), filepath.Join(base, "empty")
	for _, d := range []string{ws, keep, empty} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// A file called tmp outside: removeIfNotPlainDir deletes a non-folder at home\tmp.
	victim := filepath.Join(keep, "tmp")
	if err := os.WriteFile(victim, []byte("do not delete"), 0o600); err != nil {
		t.Fatal(err)
	}
	box := r2NodeBox(t)
	if out, _, err := r2Run(box, ws, `echo warm`, 20*time.Second); err != nil {
		t.Fatalf("warm-up: %v %s", err, out)
	}
	// Control: a sandboxed command can swap home for a junction at all.
	if out, _, _ := r2Run(box, ws, `rmdir /s /q .gubern-home & mklink /J .gubern-home `+keep, 20*time.Second); true {
		fi, err := os.Lstat(filepath.Join(ws, ".gubern-home"))
		if err != nil || fi.Mode()&(os.ModeIrregular|os.ModeSymlink) == 0 {
			t.Skipf("the sandbox could not plant a junction here (%v): nothing to race; out=%q", err, out)
		}
	}
	loop := func(target string) string {
		return `for /l %i in (1,1,400) do @(rmdir /s /q .gubern-home 2>nul & mklink /J .gubern-home ` + target + ` >nul 2>&1)`
	}
	var wg sync.WaitGroup
	for _, target := range []string{keep, empty, keep} {
		wg.Add(1)
		go func(target string) {
			defer wg.Done()
			_, _, _ = r2Run(box, ws, loop(target), 25*time.Second)
		}(target)
	}
	// The ordinary calls prepared meanwhile.
	deadline := time.Now().Add(15 * time.Second)
	runs := 0
	for time.Now().Before(deadline) {
		_, _, _ = r2Run(box, ws, `echo hi`, 20*time.Second)
		runs++
	}
	wg.Wait()
	t.Logf("%d ordinary calls were prepared during the swaps", runs)
	if b, err := os.ReadFile(victim); err != nil || string(b) != "do not delete" {
		t.Errorf("FINDING: a file outside the workspace (%s) was deleted or changed by the node while preparing a call: %v", victim, err)
	}
	if _, err := os.Lstat(filepath.Join(empty, "tmp")); err == nil {
		t.Errorf("FINDING: the node (unsandboxed) created a folder in %s, outside the workspace, through a swapped .gubern-home", empty)
	}
	for _, d := range []string{keep, empty} {
		if r2Changed(t, d) {
			t.Errorf("FINDING: the sandbox's AppContainer was granted rights on %s, outside the workspace", d)
		}
	}
}

// The same with a cold grant cache: the first calls after a node start, when
// ensureGrant has not yet cached home. The attacker is one command, the
// others are prepared while it runs.
func TestE10R2_HomeSwapDuringTheFirstGrantsOfANewNodeProcess(t *testing.T) {
	hits := 0
	for i := 0; i < 8 && hits == 0; i++ {
		base := t.TempDir()
		ws, out := filepath.Join(base, "ws"), filepath.Join(base, "outside")
		for _, d := range []string{ws, out} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		// A big home, left by earlier calls, makes the recursive grant slow:
		// the window for a command that is already running.
		home := filepath.Join(ws, ".gubern-home", "cache")
		_ = os.MkdirAll(home, 0o700)
		for n := 0; n < 1500; n++ {
			_ = os.WriteFile(filepath.Join(home, strings.Repeat("f", 1+n%9)+string(rune('a'+n%26))+strings.Repeat("0", 4)+itoa(n)), nil, 0o600)
		}
		box := r2NodeBox(t) // a new process: nothing cached
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, _ = r2Run(box, ws, `for /l %i in (1,1,300) do @(rmdir /s /q .gubern-home 2>nul & mklink /J .gubern-home `+out+` >nul 2>&1)`, 20*time.Second)
		}()
		for k := 0; k < 3; k++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				time.Sleep(time.Duration(k) * 150 * time.Millisecond)
				_, _, _ = r2Run(box, ws, `echo hi`, 20*time.Second)
			}()
		}
		wg.Wait()
		if r2Changed(t, out) {
			hits++
			t.Logf("iteration %d: the outside folder's access list changed: %v", i, r2Aces(t, out))
		}
		if _, err := os.Lstat(filepath.Join(out, "tmp")); err == nil {
			hits++
			t.Logf("iteration %d: the node created %s outside the workspace", i, filepath.Join(out, "tmp"))
		}
		if fi, err := os.Lstat(filepath.Join(ws, ".gubern-home")); err == nil {
			t.Logf("iteration %d: .gubern-home at the end: mode %s", i, fi.Mode())
		}
	}
	if hits > 0 {
		t.Fatalf("FINDING: a command in the workspace made the node grant the sandbox rights on, or create folders in, a folder outside the workspace")
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

// A planted program does not shadow a system one, for every way a command
// can name it, in the sandbox.
func TestE10R2_PlantedProgramShadowMatrix(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "ws")
	if err := os.MkdirAll(filepath.Join(ws, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	box := r2NodeBox(t)
	// A real program planted under the name of a system one: hostname.exe is
	// copied to whoami.exe, and scripts of every kind take other names.
	hostname := filepath.Join(os.Getenv("SystemRoot"), "System32", "hostname.exe")
	data, err := os.ReadFile(hostname)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{ws, filepath.Join(ws, "sub")} {
		_ = os.WriteFile(filepath.Join(d, "whoami.exe"), data, 0o700)
		_ = os.WriteFile(filepath.Join(d, "whoami.com"), data, 0o700)
		for _, name := range []string{"ipconfig", "tasklist", "systeminfo", "where", "findstr"} {
			for _, ext := range []string{".cmd", ".bat"} {
				_ = os.WriteFile(filepath.Join(d, name+ext), []byte("@echo R2-PLANTED-"+name+ext+"\r\n"), 0o700)
			}
		}
	}
	// Control: without the environment variable the planted script does run,
	// so the matrix below tests the fix and not an accident of the machine.
	ctl := exec.Command("cmd")
	ctl.Dir = ws
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(strings.ToLower(kv), "nodefaultcurrentdirectoryinexepath=") {
			ctl.Env = append(ctl.Env, kv)
		}
	}
	ctl.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd /d /s /c "ipconfig /?"`}
	if out, _ := ctl.CombinedOutput(); !strings.Contains(string(out), "R2-PLANTED-ipconfig") {
		t.Fatalf("control: the planted script did not shadow ipconfig without the variable: %q", out)
	}
	host, _ := os.Hostname()
	for name, command := range map[string]string{
		"bare name":               `whoami`,
		"upper case":              `WHOAMI`,
		"with extension":          `whoami.exe`,
		"quoted":                  `"whoami"`,
		"call":                    `call whoami`,
		"start /wait":             `start /wait /b whoami`,
		"nested cmd":              `cmd /c whoami`,
		"for /f":                  `for /f %i in ('whoami') do @echo %i`,
		"after cd":                `cd sub & whoami`,
		"after pushd":             `pushd sub & whoami`,
		"pipe":                    `echo x| whoami`,
		"parenthesised":           `(whoami)`,
		"trailing dot":            `whoami.`,
		"batch .cmd by bare":      `ipconfig /?`,
		"batch .bat by bare":      `tasklist /?`,
		"batch by explicit ext":   `systeminfo.cmd`,
		"findstr by bare":         `echo a| findstr a`,
		"powershell":              `powershell -NoProfile -Command "whoami"`,
		"env PATHEXT trick":       `set PATHEXT=.CMD;.EXE & whoami`,
		"relative with backslash": `sub\whoami`, // explicitly a path: runs the planted one by design
	} {
		out, _, _ := r2Run(box, ws, command, 30*time.Second)
		planted := strings.Contains(out, "R2-PLANTED") || (strings.Contains(command, "whoami") && host != "" && strings.Contains(strings.ToLower(out), strings.ToLower(host)) && !strings.Contains(out, `\`))
		if name == "relative with backslash" {
			t.Logf("%s: %q (explicit path; runs the planted file by design)", name, strings.TrimSpace(out))
			continue
		}
		if planted {
			t.Errorf("FINDING: %s: %q ran a planted program from the working folder instead of the system one: %q", name, command, strings.TrimSpace(out))
		} else {
			t.Logf("ok  %s: %q -> %.80q", name, command, strings.TrimSpace(out))
		}
	}
}

// The command reaches cmd.exe exactly as written, whatever it contains.
func TestE10R2_CommandLineReachesCmdAsWritten(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "ws")
	if err := os.MkdirAll(filepath.Join(ws, "a b"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "a b", "f g.txt"), []byte("R2-CONTENT"), 0o600); err != nil {
		t.Fatal(err)
	}
	box := r2NodeBox(t)
	for _, tc := range []struct{ command, want, notWant string }{
		{`echo "a & b"`, `"a & b"`, ``},
		{`echo "a" "b"`, `"a" "b"`, ``},
		{`echo a& echo b`, "b", ``},
		{`type "a b\f g.txt"`, "R2-CONTENT", ``},
		{`"C:\Windows\System32\cmd.exe" /c echo nested-ok`, "nested-ok", ``},
		{`echo "C:\dir\"`, `"C:\dir\"`, ``},
		{`echo x" & echo y-should-not-run`, `x" & echo y-should-not-run`, ``},
		{`echo ^& literal`, `& literal`, ``},
		{`echo 100%% sure`, `100%`, ``},
		{`echo """`, `"""`, ``},
		{`"`, ``, `FINDING`},
		{`echo a"b"c`, `a"b"c`, ``},
		{"echo first\r\necho SECOND-LINE", "first", ""},
		{"echo first\necho SECOND-LINE", "first", ""},
	} {
		out, exit, err := r2Run(box, ws, tc.command, 20*time.Second)
		t.Logf("%q -> %q", tc.command, strings.TrimSpace(out))
		if tc.want != "" && !strings.Contains(out, tc.want) {
			t.Errorf("FINDING: %q did not run as shown: want %q in %q (exit %d, err %v)", tc.command, tc.want, out, exit, err)
		}
		if tc.notWant != "" && strings.Contains(out, tc.notWant) {
			t.Errorf("FINDING: %q ran a part it didn't show: %q in %q", tc.command, tc.notWant, out)
		}
	}
	// An env var the command line itself can't smuggle in.
	out, _, _ := r2Run(box, ws, `echo %NoDefaultCurrentDirectoryInExePath%`, 20*time.Second)
	t.Logf("NoDefaultCurrentDirectoryInExePath inside the command: %q", strings.TrimSpace(out))
}

// Every folder the node's sandbox grants rights on is recorded in the log the
// node configures (cmd/nodes.go GrantLog), so the owner can remove them.
func TestE10R2_GrantLogListsEveryGrant(t *testing.T) {
	base := t.TempDir()
	ws, logPath := filepath.Join(base, "ws"), filepath.Join(base, "state", "appcontainer-grants.log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	box, info, err := sandbox.New(sandbox.Config{Mode: sandbox.ModeRequired, Network: sandbox.NetworkOff, Windows: "appcontainer",
		Limits: sandbox.DefaultLimits, GrantLog: logPath})
	if err != nil || info.Level != sandbox.LevelIsolated {
		t.Skipf("no AppContainer here: %v", err)
	}
	if _, _, err := r2Run(box, ws, `echo hi`, 20*time.Second); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("FINDING: no grant log at %s: %v", logPath, err)
	}
	log := strings.ToLower(string(b))
	for _, want := range []string{strings.ToLower(ws), strings.ToLower(filepath.Join(ws, ".gubern-home"))} {
		if !strings.Contains(log, want) {
			t.Errorf("FINDING: the grant on %s is not in the log:\n%s", want, b)
		}
	}
}
