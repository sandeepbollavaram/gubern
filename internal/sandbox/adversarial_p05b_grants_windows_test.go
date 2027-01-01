//go:build windows

package sandbox

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// An install made by the earlier version gave every workspace Modify on the
// shared home. The homes of the new layout sit inside it and inherit that.
func TestP05b_EarlierSharedHomeGrantReachesOtherHomes(t *testing.T) {
	a, b := newGrantFixture(t), newGrantFixture(t)
	b.box.profilePrefix = a.box.profilePrefix
	shared := filepath.Clean(t.TempDir())
	// The earlier version: workspace A granted on the shared home itself.
	a.p.Home = shared
	if err := a.prepare(); err != nil {
		t.Fatal(err)
	}
	// This version, same install: B gets its own home under it.
	a.p.Home = Limits{Home: shared}.ForWorkspace(a.p.Writable).Home
	b.box = a.box
	b.p.Home = Limits{Home: shared}.ForWorkspace(b.p.Writable).Home
	if err := a.prepare(); err != nil {
		t.Fatal(err)
	}
	if err := b.prepare(); err != nil {
		t.Fatal(err)
	}
	sid, err := profileSID(a.box.profileName(a.p.Writable))
	if err != nil {
		t.Fatal(err)
	}
	if _, n := grantACL(t, b.p.Home, sid); n != 0 {
		t.Errorf("FINDING: workspace A still has a permission on workspace B's private home")
	}
}

// A command may refuse to share its folder at all.
func TestP05b_UnsharedHandleBlocksRemoval(t *testing.T) {
	f := newGrantFixture(t)
	if err := f.prepare(); err != nil {
		t.Fatal(err)
	}
	p, _ := windows.UTF16PtrFromString(f.p.Writable)
	h, err := windows.CreateFile(p, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Fatal(err)
	}
	err = f.box.RetireWorkspace(f.p.Writable)
	_ = windows.CloseHandle(h)
	if err != nil {
		t.Errorf("FINDING: a handle that shares nothing still stops the removal: %v", err)
	}
	_ = os.Remove("")
}
