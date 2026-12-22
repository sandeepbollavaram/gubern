//go:build windows

package nodes

import (
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/sandeepbollavaram/vortex/internal/sandbox"
)

// r2Junction makes link (an existing empty folder) a junction to target with
// one ioctl, the way a program in the sandbox could without mklink's check
// of the target.
func r2Junction(link, target string) error {
	p, err := windows.UTF16PtrFromString(link)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	sub := utf16.Encode([]rune(`\??\` + target))
	print := utf16.Encode([]rune(target))
	subBytes, printBytes := len(sub)*2, len(print)*2
	buf := make([]byte, 8+8+subBytes+2+printBytes+2)
	binary.LittleEndian.PutUint32(buf[0:], 0xA0000003) // IO_REPARSE_TAG_MOUNT_POINT
	binary.LittleEndian.PutUint16(buf[4:], uint16(len(buf)-8))
	binary.LittleEndian.PutUint16(buf[8:], 0)                   // SubstituteNameOffset
	binary.LittleEndian.PutUint16(buf[10:], uint16(subBytes))   // SubstituteNameLength
	binary.LittleEndian.PutUint16(buf[12:], uint16(subBytes+2)) // PrintNameOffset
	binary.LittleEndian.PutUint16(buf[14:], uint16(printBytes)) // PrintNameLength
	off := 16
	for _, u := range sub {
		binary.LittleEndian.PutUint16(buf[off:], u)
		off += 2
	}
	off += 2
	for _, u := range print {
		binary.LittleEndian.PutUint16(buf[off:], u)
		off += 2
	}
	var n uint32
	return windows.DeviceIoControl(h, 0x900A4, &buf[0], uint32(len(buf)), nil, 0, &n, nil)
}

var _ = unsafe.Sizeof(0)

// Prepare (the node, unsandboxed) against a swapper that can do what a
// sandboxed command can do to .gubern-home: replace it with a junction to a
// folder outside the workspace, as fast as it likes. The grant for home is
// cached after the first call, so what remains is the removal and creation
// of folders at home\tmp. Nothing outside the workspace may change.
func TestE10R2_PrepareRacesAJunctionSwapOfHome(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "ws")
	keep, empty := filepath.Join(base, "keep"), filepath.Join(base, "empty")
	for _, d := range []string{ws, keep, empty} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	victim := filepath.Join(keep, "tmp")
	if err := os.WriteFile(victim, []byte("do not delete"), 0o600); err != nil {
		t.Fatal(err)
	}
	box := r2NodeBox(t)
	policy := sandbox.Policy{Writable: ws, Dir: ws, Network: sandbox.NetworkOff, Limits: sandbox.DefaultLimits}
	prep := func() error {
		cmd := exec.Command("cmd", "/c", "echo")
		cmd.Dir = ws
		proc, err := box.Prepare(cmd, policy)
		if err == nil {
			proc.Close()
		}
		return err
	}
	if err := prep(); err != nil {
		t.Fatalf("warm-up: %v", err)
	}
	home := filepath.Join(ws, ".gubern-home")
	// Control: the junction primitive works here.
	_ = os.RemoveAll(home)
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := r2Junction(home, empty); err != nil {
		t.Skipf("can't make a junction here: %v", err)
	}
	if fi, err := os.Lstat(filepath.Join(home, "tmp")); err == nil {
		t.Fatalf("control: junction target isn't empty: %v", fi.Name())
	}
	_ = os.Remove(home)

	var stop atomic.Bool
	var wg sync.WaitGroup
	var swaps atomic.Int64
	wg.Add(1)
	go func() {
		defer wg.Done()
		targets := []string{keep, empty}
		for i := 0; !stop.Load(); i++ {
			_ = os.RemoveAll(home)
			if os.Mkdir(home, 0o700) == nil && r2Junction(home, targets[i%2]) == nil {
				swaps.Add(1)
			}
		}
	}()
	deadline := time.Now().Add(30 * time.Second)
	preps, fails := 0, 0
	for time.Now().Before(deadline) {
		if err := prep(); err != nil {
			fails++
		}
		preps++
	}
	stop.Store(true)
	wg.Wait()
	t.Logf("%d Prepare calls (%d failed) against %d swaps", preps, fails, swaps.Load())
	if b, err := os.ReadFile(victim); err != nil || string(b) != "do not delete" {
		t.Errorf("FINDING: a file outside the workspace (%s) was deleted by Prepare through a swapped .gubern-home: %v", victim, err)
	}
	if _, err := os.Lstat(filepath.Join(empty, "tmp")); err == nil {
		t.Errorf("FINDING: Prepare (the node, unsandboxed) created %s outside the workspace through a swapped .gubern-home", filepath.Join(empty, "tmp"))
	}
	if r2Changed(t, keep) || r2Changed(t, empty) {
		t.Errorf("FINDING: the sandbox was granted rights on a folder outside the workspace")
	}
}

// The same against the first grants of a new node process (nothing cached):
// call A is prepared and starts running (here: the swapper starts), call B is
// still being prepared. B's recursive grant on home must not be applied
// through A's junction.
func TestE10R2_ColdGrantRacesAJunctionSwapOfHome(t *testing.T) {
	granted := 0
	for i := 0; i < 24 && granted == 0; i++ {
		base := t.TempDir()
		ws, outside := filepath.Join(base, "ws"), filepath.Join(base, "outside")
		for _, d := range []string{ws, outside} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		// A home with many files, as earlier calls leave it: the grant takes a while.
		cache := filepath.Join(ws, ".gubern-home", "cache")
		_ = os.MkdirAll(cache, 0o700)
		for n := 0; n < 800; n++ {
			_ = os.WriteFile(filepath.Join(cache, "f"+itoa(n)), nil, 0o600)
		}
		box := r2NodeBox(t)
		policy := sandbox.Policy{Writable: ws, Dir: ws, Network: sandbox.NetworkOff, Limits: sandbox.DefaultLimits}
		home := filepath.Join(ws, ".gubern-home")
		var wg sync.WaitGroup
		var stop atomic.Bool
		swapper := func() {
			for !stop.Load() {
				_ = os.RemoveAll(home)
				if os.Mkdir(home, 0o700) == nil {
					_ = r2Junction(home, outside)
				}
			}
		}
		var once sync.Once
		prep := func(delay time.Duration) {
			defer wg.Done()
			time.Sleep(delay)
			cmd := exec.Command("cmd", "/c", "echo")
			cmd.Dir = ws
			proc, err := box.Prepare(cmd, policy)
			if err == nil {
				proc.Close()
			}
			once.Do(func() { wg.Add(1); go func() { defer wg.Done(); swapper() }() }) // A is "running" now
		}
		wg.Add(3)
		go prep(0)
		go prep(time.Duration(10+i*7) * time.Millisecond)
		go prep(time.Duration(30+i*11) * time.Millisecond)
		time.Sleep(3 * time.Second)
		stop.Store(true)
		wg.Wait()
		if r2Changed(t, outside) {
			granted++
			t.Logf("iteration %d: %v", i, r2Aces(t, outside))
		}
	}
	if granted > 0 {
		t.Fatalf("FINDING: while one call was running, another call's preparation granted the sandbox rights on a folder outside the workspace (through a swapped .gubern-home)")
	}
}

// TestE10R2_HelperSwapHomeLoop is not a test of its own: copied into a
// workspace and run INSIDE the sandbox (by the end-to-end test below), it
// swaps .gubern-home for a junction to the folder named in r2job.txt, over
// and over, with raw ioctls.
func TestE10R2_HelperSwapHomeLoop(t *testing.T) {
	job, err := os.ReadFile("r2job.txt")
	if err != nil {
		t.Skip("only runs as the sandboxed helper")
	}
	targets := strings.Split(strings.TrimSpace(string(job)), "\n")
	deadline := time.Now().Add(14 * time.Second)
	made, failed := 0, 0
	var last error
	for i := 0; time.Now().Before(deadline); i++ {
		_ = os.RemoveAll(".gubern-home")
		if err := os.Mkdir(".gubern-home", 0o700); err != nil {
			failed++
			last = fmt.Errorf("mkdir: %w", err)
			continue
		}
		if err := r2Junction(mustAbs(".gubern-home"), strings.TrimSpace(targets[i%len(targets)])); err != nil {
			failed++
			last = fmt.Errorf("junction: %w", err)
			continue
		}
		made++
	}
	_ = os.WriteFile("r2result.txt", []byte(fmt.Sprintf("made=%d failed=%d last=%v\n", made, failed, last)), 0o600)
}

func mustAbs(p string) string {
	a, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	return a
}

// End to end: a program the command itself runs inside the real sandbox
// replaces .gubern-home by junctions to folders outside while the node
// prepares and runs more calls in the same workspace.
func TestE10R2_SandboxedProgramSwapsHomeWhileTheNodePreparesCalls(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "ws")
	keep, empty := filepath.Join(base, "keep"), filepath.Join(base, "empty")
	for _, d := range []string{ws, keep, empty} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	victim := filepath.Join(keep, "tmp")
	if err := os.WriteFile(victim, []byte("do not delete"), 0o600); err != nil {
		t.Fatal(err)
	}
	self, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "r2.exe"), self, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "r2job.txt"), []byte(keep+"\n"+empty+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	box := r2NodeBox(t)
	if out, _, err := r2Run(box, ws, `echo warm`, 20*time.Second); err != nil {
		t.Fatalf("warm-up: %v %s", err, out)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		out, exit, err := r2Run(box, ws, `.\r2.exe -test.run=TestE10R2_HelperSwapHomeLoop`, 40*time.Second)
		t.Logf("attacker program: exit=%d err=%v out=%.300q", exit, err, out)
	}()
	time.Sleep(1500 * time.Millisecond)
	runs := 0
	for end := time.Now().Add(12 * time.Second); time.Now().Before(end); runs++ {
		_, _, _ = r2Run(box, ws, `echo hi`, 20*time.Second)
	}
	wg.Wait()
	res, _ := os.ReadFile(filepath.Join(ws, "r2result.txt"))
	t.Logf("%d ordinary calls; the sandboxed program reported: %s", runs, strings.TrimSpace(string(res)))
	if !strings.Contains(string(res), "made=") || strings.Contains(string(res), "made=0 ") {
		t.Skipf("the sandboxed program could not make a junction to an outside folder (%s): nothing to race", strings.TrimSpace(string(res)))
	}
	if b, err := os.ReadFile(victim); err != nil || string(b) != "do not delete" {
		t.Errorf("FINDING: a file outside the workspace (%s) was deleted by the node while preparing a call, after a sandboxed program swapped .gubern-home for a junction: %v", victim, err)
	}
	if _, err := os.Lstat(filepath.Join(empty, "tmp")); err == nil {
		t.Errorf("FINDING: the node (unsandboxed) created %s, outside the workspace, after a sandboxed program swapped .gubern-home for a junction", filepath.Join(empty, "tmp"))
	}
}
