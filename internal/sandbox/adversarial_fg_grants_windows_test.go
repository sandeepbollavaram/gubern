//go:build windows

package sandbox

// Final security gate (2026-12-14, added scope): the AppContainer grant
// lifecycle. A test that shows a real problem fails with "FINDING:".

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func fgSDDL(t *testing.T, path string) string {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("security of %s: %v", path, err)
	}
	return sd.String()
}

func fgJunction(t *testing.T, link, target string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Skipf("can't make a junction here: %v %s", err, out)
	}
}

// Revocation leaves the workspace's own DACL exactly as it was, protection
// flag included, and leaves children (an explicit ACE on a file, a folder
// with a protected DACL) unchanged.
func TestFG_RevokeRestoresProtectedDACLAndChildren(t *testing.T) {
	f := newGrantFixture(t)
	ws := f.p.Writable
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	me := "*" + user.User.Sid.String()
	if out, err := exec.Command("icacls", ws, "/inheritance:r", "/grant", me+":(OI)(CI)F", "/q").CombinedOutput(); err != nil {
		t.Fatalf("icacls: %v %s", err, out)
	}
	file := filepath.Join(ws, "f.txt")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("icacls", file, "/grant", "*S-1-5-32-545:(R)", "/q").CombinedOutput(); err != nil {
		t.Fatalf("icacls: %v %s", err, out)
	}
	prot := filepath.Join(ws, "prot")
	if err := os.Mkdir(prot, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("icacls", prot, "/inheritance:r", "/grant", me+":(OI)(CI)F", "/q").CombinedOutput(); err != nil {
		t.Fatalf("icacls: %v %s", err, out)
	}
	before := map[string]string{ws: fgSDDL(t, ws), file: fgSDDL(t, file), prot: fgSDDL(t, prot)}
	if err := f.prepare(); err != nil {
		t.Fatal(err)
	}
	if err := f.box.RevokeWorkspace(ws); err != nil {
		t.Fatal(err)
	}
	for p, b := range before {
		if got := fgSDDL(t, p); got != b {
			t.Errorf("FINDING: revoking the workspace's grants changed %s's DACL:\n before %s\n after  %s", p, b, got)
		}
	}
}

// A command in the workspace can make a junction to an outside folder.
// Neither the grant (icacls with inheritance) nor its revocation may change
// the outside folder's DACL.
func TestFG_GrantAndRevokeDoNotCrossAWorkspaceJunction(t *testing.T) {
	f := newGrantFixture(t)
	outside := filepath.Clean(t.TempDir())
	if err := os.WriteFile(filepath.Join(outside, "o.txt"), []byte("o"), 0o600); err != nil {
		t.Fatal(err)
	}
	fgJunction(t, filepath.Join(f.p.Writable, "escape"), outside)
	before := fgSDDL(t, outside)
	beforeFile := fgSDDL(t, filepath.Join(outside, "o.txt"))
	if err := f.prepare(); err != nil {
		t.Fatal(err)
	}
	if got := fgSDDL(t, outside); got != before {
		t.Errorf("FINDING: granting the workspace changed the DACL of a folder outside it, reached through a junction inside it:\n before %s\n after  %s", before, got)
	}
	if err := f.box.RevokeWorkspace(f.p.Writable); err != nil {
		t.Fatal(err)
	}
	if got := fgSDDL(t, outside); got != before {
		t.Errorf("FINDING: revoking changed the outside folder's DACL through a junction:\n before %s\n after  %s", before, got)
	}
	if got := fgSDDL(t, filepath.Join(outside, "o.txt")); got != beforeFile {
		t.Errorf("FINDING: revoking changed an outside file's DACL through a junction")
	}
}

// FG-SB-2: the link-resolution fallback in ensureGrant applies to the
// workspace path itself. When one workspace lies inside another, a command
// in the outer workspace (which may write there) can turn the inner
// workspace's folder into a junction to any folder the owner can change;
// the inner workspace's next command then grants its AppContainer Modify on
// that folder.
func TestFG_NestedWorkspaceJunctionGrantsOutsideFolder(t *testing.T) {
	f := newGrantFixture(t)
	outer := f.p.Writable
	inner := filepath.Join(outer, "inner")
	victim := filepath.Clean(t.TempDir())
	// What a command in the outer workspace can do: replace inner with a link.
	fgJunction(t, inner, victim)
	f.p.Writable, f.p.Dir = inner, inner
	innerName := f.box.profileName(inner)
	sid, err := profileSID(innerName)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.box.RevokeWorkspace(inner) })
	err = f.prepare()
	if _, n := grantACL(t, victim, sid); n > 0 {
		t.Errorf("FINDING: a workspace path replaced by a junction (by a command in an enclosing workspace) made Prepare grant Modify to that workspace's AppContainer on the junction's target %s (appcontainer_windows.go ensureGrant resolveFolder fallback); prepare err=%v", victim, err)
	}
}

// A torn last line in the grant journal (a crash during record) or a pending
// record whose folder was replaced makes the adapter fail to start. Under
// mode "auto" New then returns no sandbox at all: commands run with neither
// the AppContainer nor the Job Object.
func TestFG_TornJournalDowngradesAutoToNoSandbox(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "appcontainer-grants.log")
	if err := os.WriteFile(log+".jsonl", []byte(`{"profile":"gubern.ws.0123","sid":"S-1-15-2-1","path":"C:\\x","rights":"M","identity":{"vol`), 0o600); err != nil {
		t.Fatal(err)
	}
	box, info, err := New(Config{Mode: ModeAuto, Windows: "appcontainer", GrantLog: log, Limits: DefaultLimits})
	if err == nil && box == nil {
		t.Errorf("FINDING: a torn grant-journal line made mode auto with windows: appcontainer start with no sandbox at all (adapter %q, reason %q); sandbox.go newWithAdapter falls back to none on any adapter error, and grants_windows.go readGrants fails on the torn line", info.Adapter, info.Reason)
	}
	_, _, rerr := New(Config{Mode: ModeRequired, Windows: "appcontainer", GrantLog: log, Limits: DefaultLimits})
	if rerr == nil {
		t.Error("required mode accepted a torn journal")
	} else {
		t.Logf("required mode refuses to start until the journal is repaired by hand: %v", rerr)
	}
}

// The Prepare mutex: one Prepare blocked (here by icacls over a large tree)
// holds every other workspace's commands. Measured, not failed: reported as
// a timing observation.
func TestFG_PrepareSerializedAcrossWorkspaces(t *testing.T) {
	f := newGrantFixture(t)
	g := newGrantFixture(t)
	// Make f's first grant slow: many files to propagate inheritance to.
	for i := range 3000 {
		if err := os.WriteFile(filepath.Join(f.p.Writable, fmt.Sprintf("f%05d", i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Both fixtures need the same adapter for the mutex to matter.
	g.box = f.box
	g.name = f.box.profileName(g.p.Writable)
	t.Cleanup(func() { _ = f.box.RevokeWorkspace(g.p.Writable) })
	var wg sync.WaitGroup
	var slow time.Duration
	wg.Add(1)
	go func() {
		defer wg.Done()
		s := time.Now()
		_ = f.prepare()
		slow = time.Since(s)
	}()
	time.Sleep(20 * time.Millisecond)
	s := time.Now()
	if err := g.prepare(); err != nil {
		t.Fatal(err)
	}
	other := time.Since(s)
	wg.Wait()
	t.Logf("first grant over 3000 files took %v; another workspace's Prepare waited %v", slow, other)
}
