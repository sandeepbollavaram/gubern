//go:build windows

package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// A removal that failed is journaled in words an earlier version knows, so
// going back to one doesn't cost the install its isolation.
func TestGrantRevokingReadsAsPendingToEarlierVersions(t *testing.T) {
	f := newGrantFixture(t)
	if err := f.prepare(); err != nil {
		t.Fatal(err)
	}
	r := f.box.records(f.name)[0]
	if err := f.box.record(r, stateRevoking); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(f.box.journal)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	last := lines[len(lines)-1]
	if !strings.Contains(last, `"state":"pending"`) || !strings.Contains(last, `"revoking":true`) {
		t.Errorf("journaled as %s", last)
	}
	if err := f.box.readGrants(); err != nil {
		t.Fatal(err)
	}
	if got := f.box.grantState(r.key()); got != stateRevoking {
		t.Errorf("read back as %q", got)
	}
	if name := f.box.profileName(f.p.Writable); name == f.name {
		t.Error("the workspace still uses the profile whose permission may be in force")
	}
}

// One folder that can't be dealt with at start doesn't stop the others.
func TestGrantReconcileGoesOnAfterAFailure(t *testing.T) {
	f := newGrantFixture(t)
	if err := f.prepare(); err != nil {
		t.Fatal(err)
	}
	// Two removals to finish; the first folder refuses.
	var held, free grantRecord
	for _, r := range f.box.records(f.name) {
		switch {
		case strings.EqualFold(r.Path, f.p.Home):
			held = r
		case strings.EqualFold(r.Path, f.p.ReadPaths[0]):
			free = r
		}
	}
	if held.Path == "" || free.Path == "" {
		t.Skip("the temp folder's real name differs from its path here")
	}
	for _, r := range []grantRecord{held, free} {
		if err := f.box.record(r, stateRevoking); err != nil {
			t.Fatal(err)
		}
	}
	// A record whose SID is no SID fails in settle, after the folder is open.
	bad := held
	bad.SID = "not-a-sid"
	if err := f.box.record(bad, stateRevoking); err != nil {
		t.Fatal(err)
	}
	if err := f.box.Reconcile(); err != nil {
		t.Fatal(err)
	}
	for _, r := range []grantRecord{held, free} {
		if st := f.box.grantState(r.key()); st != "" {
			t.Errorf("%s is still %q", r.Path, st)
		}
		if _, n := grantACL(t, r.Path, f.sid); n != 0 {
			t.Errorf("%s keeps its permission", r.Path)
		}
	}
	if f.box.grantState(bad.key()) != stateRevoking {
		t.Error("the failed one should be tried again at the next start")
	}
	_ = f.box.record(bad, "removed")
}

// The shared home's old permission goes even when the install's first command
// after the upgrade is another workspace's, and a workspace's own folder is
// left alone.
func TestClearHomeRoot(t *testing.T) {
	a, b := newGrantFixture(t), newGrantFixture(t)
	shared := filepath.Clean(t.TempDir())
	a.p.Home = shared
	if err := a.prepare(); err != nil {
		t.Fatal(err)
	}
	b.box.profilePrefix, b.box.journal, b.box.grantLog = a.box.profilePrefix, a.box.journal, a.box.grantLog
	if err := b.box.readGrants(); err != nil {
		t.Fatal(err)
	}
	b.p.Home = Limits{Home: shared}.ForWorkspace(b.p.Writable).Home
	// Held by a handle that shares nothing: no excuse.
	p, _ := windows.UTF16PtrFromString(shared)
	h, err := windows.CreateFile(p, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Fatal(err)
	}
	err = b.box.clearHomeRoot(shared)
	_ = windows.CloseHandle(h)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.prepare(); err != nil {
		t.Fatal(err)
	}
	sid, err := profileSID(a.box.profileName(a.p.Writable))
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{shared, b.p.Home} {
		if _, n := grantACL(t, dir, sid); n != 0 {
			t.Errorf("the other workspace can still write in %s", dir)
		}
	}
	if _, n := grantACL(t, a.p.Writable, sid); n == 0 {
		t.Error("the other workspace lost its own folder")
	}
}
