//go:build windows

package sandbox

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

type grantFixture struct {
	box     *appContainerSandbox
	p       Policy
	program string
	name    string
	sid     *windows.SID
}

func newGrantFixture(t *testing.T) *grantFixture {
	t.Helper()
	return newGrantFixtureWithConfig(t, Config{Mode: ModeRequired, Network: NetworkOff})
}

func newGrantFixtureWithConfig(t *testing.T, cfg Config) *grantFixture {
	t.Helper()
	cfg.Windows = "appcontainer"
	cfg.GrantLog = filepath.Join(t.TempDir(), "appcontainer-grants.log")
	sb, info, err := New(cfg)
	if err != nil {
		if !errors.Is(err, ErrUnavailable) {
			t.Fatal(err)
		}
		requireSandbox(t, false, err.Error())
	}
	requireSandbox(t, sb != nil, info.Reason)
	s, ok := sb.(*appContainerSandbox)
	if !ok || info.Adapter != "appcontainer" || info.Level != LevelIsolated || info.Label() != "Isolated (Windows)" {
		t.Fatalf("unexpected adapter %T: %+v", sb, info)
	}
	// Never reuse a production profile, even if a temp path is recycled.
	s.profilePrefix = "gubern.astra2-test." + strings.ToLower(rand.Text()) + "."
	ws := filepath.Join(t.TempDir(), "workspace")
	if err := os.Mkdir(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	name := s.profileName(ws)
	sid, err := profileSID(name)
	if err != nil {
		t.Fatal(err)
	}
	f := &grantFixture{box: s, name: name, sid: sid, program: filepath.Clean(t.TempDir()),
		p: Policy{Writable: ws, Dir: ws, Network: cfg.Network, Limits: cfg.Limits}}
	f.p.Home = filepath.Clean(t.TempDir())
	f.p.ReadPaths = []string{filepath.Clean(t.TempDir())}
	t.Cleanup(func() {
		if err := f.box.RevokeWorkspace(ws); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	return f
}

func (f grantFixture) prepare() error {
	cmd := &exec.Cmd{Path: filepath.Join(f.program, "fixture.exe"), Dir: f.p.Dir}
	proc, err := f.box.Prepare(cmd, f.p)
	if err == nil {
		proc.Close()
	}
	return err
}

// Preserve the order and all the bytes of each other ACE, including flags.
func grantACL(t *testing.T, dir string, sid *windows.SID) ([]byte, int) {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		t.Fatalf("DACL for %s: %v", dir, err)
	}
	var other []byte
	count := 0
	for i := uint32(0); i < uint32(acl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, i, &ace); err != nil {
			t.Fatal(err)
		}
		if sid != nil && ace.Header.AceType == windows.ACCESS_ALLOWED_ACE_TYPE && sid.Equals((*windows.SID)(unsafe.Pointer(&ace.SidStart))) {
			count++
			continue
		}
		other = append(other, unsafe.Slice((*byte)(unsafe.Pointer(ace)), int(ace.Header.AceSize))...)
	}
	return other, count
}

func TestGrantLifecycle(t *testing.T) {
	f := newGrantFixture(t)
	before := map[string][]byte{}
	for _, dir := range []string{f.p.Dir, f.p.Home, f.p.ReadPaths[0], f.program} {
		before[dir], _ = grantACL(t, dir, f.sid)
	}
	if err := f.prepare(); err != nil {
		t.Fatal(err)
	}
	for dir := range before {
		if _, n := grantACL(t, dir, f.sid); n == 0 {
			t.Fatalf("missing grant on %s", dir)
		}
	}
	// A fresh adapter must be able to revoke without the original cache.
	sb, _, err := New(f.box.cfg)
	if err != nil {
		t.Fatal(err)
	}
	reopened := sb.(*appContainerSandbox)
	reopened.profilePrefix = f.box.profilePrefix
	f.box = reopened
	for range 2 {
		if err := reopened.RevokeWorkspace(f.p.Dir); err != nil {
			t.Fatal(err)
		}
	}
	for dir, original := range before {
		got, count := grantACL(t, dir, f.sid)
		if count != 0 || !bytes.Equal(original, got) {
			t.Errorf("ACL changed on %s, remaining grants %d", dir, count)
		}
	}
	// CreateAppContainerProfile returns ERROR_ALREADY_EXISTS for a live profile.
	n, _ := windows.UTF16PtrFromString(f.name)
	ptr := uintptr(unsafe.Pointer(n))
	var sid *windows.SID
	hr, _, _ := acCreateProfile.Call(ptr, ptr, ptr, 0, 0, uintptr(unsafe.Pointer(&sid)))
	if hr != 0 {
		t.Fatalf("profile was not deleted: HRESULT 0x%x", hr)
	}
	windows.FreeSid(sid)
	acDeleteProfile.Call(uintptr(unsafe.Pointer(n)))
	// Re-use the same adapter that revoked the grants.
	if err := f.prepare(); err != nil {
		t.Fatal(err)
	}
	if _, count := grantACL(t, f.p.Dir, f.sid); count == 0 {
		t.Fatal("cached grant suppressed re-grant")
	}
	if err := reopened.RevokeWorkspace(f.p.Dir); err != nil {
		t.Fatal(err)
	}
}

func TestGrantReplacementAndMissing(t *testing.T) {
	f := newGrantFixture(t)
	if err := f.prepare(); err != nil {
		t.Fatal(err)
	}
	dir := f.p.ReadPaths[0]
	sd, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	// Retain the original object so its ID cannot be immediately reused.
	original := filepath.Join(t.TempDir(), "original")
	if err := os.Rename(dir, original); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(f.program); err != nil {
		t.Fatal(err)
	}
	// Give the replacement a matching ACE. A path-only revoker would strip it.
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
	before, n := grantACL(t, dir, f.sid)
	if n == 0 {
		t.Fatal("replacement lacks the control ACE")
	}
	if err := f.box.RevokeWorkspace(f.p.Dir); err != nil {
		t.Fatalf("replacement and missing folder: %v", err)
	}
	if _, left := grantACL(t, original, f.sid); left != 0 {
		t.Fatalf("the original folder keeps %d entries where it was moved to", left)
	}
	after, count := grantACL(t, dir, f.sid)
	if !bytes.Equal(before, after) || count != n {
		t.Fatal("replacement was modified")
	}
	if err := f.box.RevokeWorkspace(f.p.Dir); err != nil {
		t.Fatal(err)
	}
}

func TestGrantJournalPrivate(t *testing.T) {
	f := newGrantFixture(t)
	if err := f.prepare(); err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	other, n := grantACL(t, f.box.journal, user.User.Sid)
	if n != 1 || len(other) != 0 {
		t.Fatalf("expected only the account's grant, got %d grants and %d other bytes", n, len(other))
	}
}

func TestGrantJournalRequiredBeforeACL(t *testing.T) {
	f := newGrantFixture(t)
	// A directory in place of the journal reliably refuses file writes.
	f.box.journal = t.TempDir()
	before, _ := grantACL(t, f.p.Dir, f.sid)
	if err := f.prepare(); err == nil || !strings.Contains(err.Error(), "journal") {
		t.Fatalf("expected a journal failure, got %v", err)
	}
	after, count := grantACL(t, f.p.Dir, f.sid)
	if !bytes.Equal(before, after) || count != 0 {
		t.Fatal("changed permissions without durable intent")
	}
}

func TestGrantReconcilePending(t *testing.T) {
	f := newGrantFixture(t)
	if err := f.prepare(); err != nil {
		t.Fatal(err)
	}
	absent := t.TempDir()
	var pending grantRecord
	for _, r := range f.box.grants {
		if r.Path == f.p.Dir {
			pending = r
		}
	}
	pending.State = "pending"
	missing := pending
	missing.Path = absent
	h, err := openDirNoFollow(absent)
	if err != nil {
		t.Fatal(err)
	}
	missing.Identity, err = folderID(h)
	windows.CloseHandle(h)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(f.box.journal, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []grantRecord{pending, missing} {
		if err := json.NewEncoder(file).Encode(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	before, _ := grantACL(t, f.p.Dir, nil)
	other, _ := grantACL(t, absent, nil)
	sb, _, err := New(f.box.cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := sb.(*appContainerSandbox)
	if err := s.readGrants(); err != nil {
		t.Fatal(err)
	}
	if s.grants[pending.key()].State != "applied" || s.grants[missing.key()].State != "" {
		t.Fatalf("wrong reconciled states: %+v", s.grants)
	}
	after, _ := grantACL(t, f.p.Dir, nil)
	still, _ := grantACL(t, absent, nil)
	if !bytes.Equal(before, after) || !bytes.Equal(other, still) {
		t.Fatal("reconciliation changed an ACL")
	}
}

// runIn builds its command from os.Args[0]. Redirect only this command to
// a disposable copy before the adapter grants the program directory.
type fixtureSandbox struct {
	Sandbox
	exe string
}

func (s fixtureSandbox) Prepare(cmd *exec.Cmd, p Policy) (Process, error) {
	cmd.Path = s.exe
	cmd.Args[0] = s.exe
	return s.Sandbox.Prepare(cmd, p)
}

func (f *grantFixture) helperSandbox(t *testing.T) Sandbox {
	t.Helper()
	exe, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(f.program, "grant-test.exe")
	if err := os.WriteFile(child, exe, 0o700); err != nil {
		t.Fatal(err)
	}
	return fixtureSandbox{Sandbox: f.box, exe: child}
}

func TestGrantChildAndPrivateHome(t *testing.T) {
	f := newGrantFixture(t)
	sb := f.helperSandbox(t)
	f.p.Home = ""
	f.p.MaxProcesses = 8
	for _, mode := range []string{"ac", "injob"} {
		out, code := runIn(t, sb, f.p, mode, 30*time.Second)
		if code != 0 || !strings.Contains(out, "=true") {
			t.Fatalf("%s: %d %s", mode, code, out)
		}
	}
	home := filepath.Join(f.p.Dir, ".gubern-home")
	log, err := os.ReadFile(f.box.grantLog)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{f.p.Dir, home, f.program, f.p.ReadPaths[0]} {
		if !strings.Contains(string(log), f.sid.String()+"\t") || !strings.Contains(string(log), "\t"+dir+"\n") {
			t.Fatalf("missing operator log entry for %s", dir)
		}
	}
	if err := f.box.RevokeWorkspace(f.p.Dir); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{f.p.Dir, home, filepath.Join(home, "tmp"), f.program, f.p.ReadPaths[0]} {
		if _, count := grantACL(t, dir, f.sid); count != 0 {
			t.Errorf("grant survived on %s", dir)
		}
	}
}

func TestGrantParallelPrepare(t *testing.T) {
	f := newGrantFixture(t)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if err := f.prepare(); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	data, err := os.ReadFile(f.box.journal)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[grantKey]string{}
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte{'\n'}) {
		var r grantRecord
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatal(err)
		}
		previous := seen[r.key()]
		if !(previous == "" && r.State == "pending" || previous == "pending" && r.State == "applied") {
			t.Fatalf("unexpected grant transition %q to %q", previous, r.State)
		}
		seen[r.key()] = r.State
	}
	if len(seen) != 4 {
		t.Fatalf("got %d distinct grants", len(seen))
	}
	for _, state := range seen {
		if state != "applied" {
			t.Fatal(state)
		}
	}
}

// A read path the owner named that is itself a junction: the grant lands on
// the folder it points to (journaled under that real path), and removing the
// workspace takes it off again. The junction itself gets no entry.
func TestGrantThroughAnOwnersJunction(t *testing.T) {
	f := newGrantFixture(t)
	target := filepath.Clean(t.TempDir())
	link := filepath.Join(t.TempDir(), "toolchain-current")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Skipf("can't make a junction here: %v %s", err, out)
	}
	f.p.ReadPaths = []string{link}
	if err := f.prepare(); err != nil {
		t.Fatalf("Prepare with a junction read path: %v", err)
	}
	if _, n := grantACL(t, target, f.sid); n == 0 {
		t.Fatal("no grant on the junction's target")
	}
	if err := f.box.RevokeWorkspace(f.p.Writable); err != nil {
		t.Fatal(err)
	}
	if _, n := grantACL(t, target, f.sid); n != 0 {
		t.Errorf("the target still has %d entries for the profile after removal", n)
	}
}
