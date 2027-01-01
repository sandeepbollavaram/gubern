//go:build windows

package sandbox

// Phase 0.5 independent re-review. Each test that shows a problem fails with
// "FINDING:". Only folders made by the test are touched.

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// holdForWrite makes a removal on dir fail, until the returned function runs:
// nobody, its owner included, may change its permissions. (Holding the folder
// open, as this did at first, doesn't stop a removal any more.)
func holdForWrite(t *testing.T, dir string) func() {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	p, err := windows.UTF16PtrFromString(dir)
	must(err)
	h, err := windows.CreateFile(p, windows.READ_CONTROL|windows.WRITE_DAC, shareAll, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	must(err)
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	must(err)
	before, _, err := sd.DACL()
	must(err)
	var deny []windows.EXPLICIT_ACCESS
	for _, who := range []string{"S-1-1-0", "S-1-3-4"} { // everyone, and the owner's own rights
		sid, err := windows.StringToSid(who)
		must(err)
		deny = append(deny, windows.EXPLICIT_ACCESS{AccessPermissions: windows.WRITE_DAC, AccessMode: windows.DENY_ACCESS,
			Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeValue: windows.TrusteeValueFromSID(sid)}})
	}
	acl, err := windows.ACLFromEntries(deny, before)
	must(err)
	must(windows.SetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, acl, nil))
	return func() {
		must(windows.SetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, before, nil))
		_ = windows.CloseHandle(h)
	}
}

// An orphan found in the same pass as another folder's failure is not
// recorded as orphaned, so the profile name does not move on.
func TestP05_OrphanLostWhenAnotherFolderFails(t *testing.T) {
	f := newGrantFixture(t)
	if err := f.prepare(); err != nil {
		t.Fatal(err)
	}
	lost := grantRecord{Profile: f.name, SID: f.sid.String(), Path: filepath.Clean(t.TempDir()), Rights: "M",
		Identity: folderIdentity{Volume: 0xdeadbeef, Index: 42}}
	if err := f.box.record(lost, "applied"); err != nil {
		t.Fatal(err)
	}
	release := holdForWrite(t, f.p.Writable)
	err := f.box.RetireWorkspace(f.p.Writable)
	release()
	t.Logf("retire: %v", err)
	if err == nil {
		t.Fatal("control: the held folder did not make the removal fail")
	}
	f.box.AdmitWorkspace(f.p.Writable)
	if got := f.box.profileName(f.p.Writable); got == f.name {
		t.Errorf("FINDING: the orphaned permission (state %q) did not move the workspace to a new profile because another folder failed in the same pass; %s would be used again", f.box.grantState(lost.key()), got)
	}
}

// A removal that fails for one folder takes the entries off the others but
// records none of that, so the workspace, once registered again, is never
// granted them again.
func TestP05_PartialRevokeLeavesStaleApplied(t *testing.T) {
	f := newGrantFixture(t)
	if err := f.prepare(); err != nil {
		t.Fatal(err)
	}
	release := holdForWrite(t, f.p.Writable)
	err := f.box.RetireWorkspace(f.p.Writable)
	release()
	if err == nil {
		t.Fatal("control: the held folder did not make the removal fail")
	}
	f.box.AdmitWorkspace(f.p.Writable)
	if err := f.prepare(); err != nil {
		t.Fatalf("registered again: %v", err)
	}
	// The workspace now has a new identity (the failed removal is on record).
	sid, err := profileSID(f.box.profileName(f.p.Writable))
	if err != nil {
		t.Fatal(err)
	}
	for name, dir := range map[string]string{"home": f.p.Home, "read path": f.p.ReadPaths[0], "program": f.program} {
		if _, n := grantACL(t, dir, sid); n == 0 {
			t.Errorf("FINDING: after a failed removal and re-registration the %s has no permission, and the journal still says applied", name)
		}
	}
}

// A removal that fails leaves the permission on the folder; nothing retries it,
// not even a restart. If that folder then moves and the path is registered
// again, the same profile can reach the old folder.
func TestP05_FailedRevokeIsNeverRetriedAndRevives(t *testing.T) {
	f := newGrantFixture(t)
	if err := f.prepare(); err != nil {
		t.Fatal(err)
	}
	ws := f.p.Writable
	release := holdForWrite(t, ws)
	err := f.box.RetireWorkspace(ws)
	release()
	if err == nil {
		t.Fatal("control: the held folder did not make the removal fail")
	}
	// Restart.
	sb, _, err := New(f.box.cfg)
	if err != nil {
		t.Fatal(err)
	}
	box := sb.(*appContainerSandbox)
	box.profilePrefix = f.box.profilePrefix
	f.box = box
	if _, n := grantACL(t, ws, f.sid); n != 0 {
		t.Errorf("FINDING: after a restart the removed workspace still carries the permission (state %q); no code path retries a failed removal", box.grantState(box.records(f.name)[0].key()))
	}
	moved := filepath.Join(filepath.Clean(t.TempDir()), "old")
	if err := os.Rename(ws, moved); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(moved) })
	if err := os.Mkdir(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := f.prepare(); err != nil {
		t.Fatal(err)
	}
	sid, err := profileSID(f.box.profileName(ws))
	if err != nil {
		t.Fatal(err)
	}
	if _, n := grantACL(t, moved, sid); n != 0 {
		t.Errorf("FINDING: the permission that could not be removed is live again for the re-registered path's profile (%s)", f.box.profileName(ws))
	}
}

// A moved folder that can't be opened for a passing reason is written off as
// orphaned instead of being kept for a retry.
func TestP05_TransientErrorOnMovedFolderBecomesOrphan(t *testing.T) {
	f := newGrantFixture(t)
	if err := f.prepare(); err != nil {
		t.Fatal(err)
	}
	dest := f.p.Writable + "-moved"
	if err := os.Rename(f.p.Writable, dest); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dest) })
	release := holdForWrite(t, dest)
	err := f.box.RevokeWorkspace(f.p.Writable)
	release()
	t.Logf("revoke: %v", err)
	if err != nil && errors.Is(err, errReplaced) {
		t.Logf("NOTE: a sharing violation on a moved folder is reported as orphaned")
	}
	if err := f.box.RevokeWorkspace(f.p.Writable); err != nil {
		t.Logf("second revoke: %v", err)
	}
	if _, n := grantACL(t, dest, f.sid); n != 0 {
		t.Errorf("FINDING: a moved folder held open at the moment of removal keeps its permission after a later removal too")
	}
}

// Removing the entry on the granted folder must also take the inherited
// copies off what is inside it, in place and after a move.
func TestP05_ChildrenLoseTheInheritedEntry(t *testing.T) {
	for _, move := range []bool{false, true} {
		f := newGrantFixture(t)
		sub := filepath.Join(f.p.Writable, "a", "b")
		if err := os.MkdirAll(sub, 0o700); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(sub, "f.txt")
		if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := f.prepare(); err != nil {
			t.Fatal(err)
		}
		if _, n := grantACL(t, file, f.sid); n == 0 {
			t.Fatal("control: the file did not inherit the entry")
		}
		dir := f.p.Writable
		if move {
			dir += "-moved"
			if err := os.Rename(f.p.Writable, dir); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.box.RetireWorkspace(f.p.Writable); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{filepath.Join(dir, "a"), filepath.Join(dir, "a", "b"), filepath.Join(dir, "a", "b", "f.txt")} {
			if _, n := grantACL(t, p, f.sid); n != 0 {
				t.Errorf("FINDING: moved=%v: %s keeps the removed workspace's entry", move, p)
			}
		}
	}
}

// A junction the owner keeps inside a workspace must not be followed by the
// grant or by the removal.
func TestP05_JunctionInsideWorkspaceNotFollowed(t *testing.T) {
	f := newGrantFixture(t)
	outside := filepath.Clean(t.TempDir())
	if err := os.WriteFile(filepath.Join(outside, "f"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	fgJunction(t, filepath.Join(f.p.Writable, "j"), outside)
	dir, file := fgSDDL(t, outside), fgSDDL(t, filepath.Join(outside, "f"))
	if err := f.prepare(); err != nil {
		t.Fatal(err)
	}
	if fgSDDL(t, outside) != dir || fgSDDL(t, filepath.Join(outside, "f")) != file {
		t.Error("FINDING: the grant went through a junction inside the workspace")
	}
	if err := f.box.RevokeWorkspace(f.p.Writable); err != nil {
		t.Fatal(err)
	}
	if fgSDDL(t, outside) != dir || fgSDDL(t, filepath.Join(outside, "f")) != file {
		t.Error("FINDING: the removal went through a junction inside the workspace")
	}
}
