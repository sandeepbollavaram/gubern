//go:build windows

package sandbox

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestGrantJournalRecovery(t *testing.T) {
	for _, torn := range []bool{true, false} {
		name := "complete-without-newline"
		if torn {
			name = "torn"
		}
		t.Run(name, func(t *testing.T) {
			f := newGrantFixture(t)
			if err := f.prepare(); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(f.box.journal)
			if err != nil {
				t.Fatal(err)
			}
			edited := bytes.TrimSuffix(data, []byte("\n"))
			if torn {
				edited = append(bytes.Clone(data), []byte(`{"profile":`)...)
			}
			if err := os.WriteFile(f.box.journal, edited, 0600); err != nil {
				t.Fatal(err)
			}
			cfg := f.box.cfg
			cfg.Mode = ModeAuto
			b, info, err := New(cfg)
			if err != nil || info.Level != LevelIsolated {
				t.Fatalf("auto lost isolation: %+v %v", info, err)
			}
			box := b.(*appContainerSandbox)
			box.profilePrefix = f.box.profilePrefix
			f.box = box
			if len(box.records(f.name)) != 4 {
				t.Fatal("lost an earlier grant")
			}
			if err := box.RevokeWorkspace(f.p.Dir); err != nil {
				t.Fatal(err)
			}
			after, err := os.ReadFile(box.journal)
			if err != nil || !bytes.HasPrefix(after, data) {
				t.Fatalf("earlier records changed: %v", err)
			}
			cfg.Mode = ModeRequired
			if _, _, err := New(cfg); err != nil {
				t.Fatalf("journal not readable after append: %v", err)
			}
		})
	}
}

func TestGrantCorruptJournalModes(t *testing.T) {
	for _, bad := range []string{"{\n", "{}\n", "bad json", "{}"} {
		cfg := Config{GrantLog: filepath.Join(t.TempDir(), "grants.log"), Windows: "appcontainer"}
		if err := os.WriteFile(cfg.GrantLog+".jsonl", []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		b, i, err := New(cfg)
		if err != nil || b == nil || i.Level != LevelContained || i.Adapter != "job-object" || !strings.Contains(i.Reason, "journal") {
			t.Fatalf("auto: %+v %v", i, err)
		}
		for _, mode := range []Mode{ModeRequired, ModeIsolated} {
			cfg.Mode = mode
			if b, _, err := New(cfg); err == nil || b != nil {
				t.Fatalf("corruption accepted in %s", mode)
			}
		}
		if data, err := os.ReadFile(cfg.GrantLog + ".jsonl"); err != nil || string(data) != bad {
			t.Fatalf("corruption was discarded: %v", err)
		}
	}
	// Simulate failure even before the Job Object can be created.
	b, _, err := newWithAdapter(Config{Windows: "appcontainer"}, func(Config) (Sandbox, error) { return nil, ErrUnavailable })
	if b != nil || !errors.Is(err, ErrUnavailable) {
		t.Errorf("no containment: %v, %v", b, err)
	}
}

// A granted folder that was moved, with another put in its place: the
// permission is found on the moved folder and taken off there, and the
// replacement is left alone.
func TestGrantReconcileAndRevocationFollowAMovedFolder(t *testing.T) {
	f := newGrantFixture(t)
	if err := f.prepare(); err != nil {
		t.Fatal(err)
	}
	var moved, other grantRecord
	for _, r := range f.box.records(f.name) {
		switch r.Path {
		case f.p.ReadPaths[0]:
			moved = r
		case f.program:
			other = r
		}
	}
	if moved.Path == "" || other.Path == "" {
		t.Fatal("missing grant records")
	}
	for _, r := range []grantRecord{moved, other} {
		if err := f.box.record(r, "pending"); err != nil {
			t.Fatal(err)
		}
	}
	dest := filepath.Join(t.TempDir(), "moved")
	if err := os.Rename(moved.Path, dest); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(moved.Path, 0700); err != nil {
		t.Fatal(err)
	}
	before := fgSDDL(t, moved.Path)
	b, _, err := New(f.box.cfg)
	if err != nil {
		t.Fatal(err)
	}
	box := b.(*appContainerSandbox)
	box.profilePrefix = f.box.profilePrefix
	f.box = box
	if box.grantState(moved.key()) != "applied" || box.grantState(other.key()) != "applied" {
		t.Fatal("pending records not reconciled")
	}
	if err := box.RevokeWorkspace(f.p.Dir); err != nil {
		t.Fatal(err)
	}
	if err := box.readGrants(); err != nil {
		t.Fatal(err)
	}
	if n := len(box.records(f.name)); n != 0 {
		t.Fatalf("%d records left", n)
	}
	if fgSDDL(t, moved.Path) != before {
		t.Fatal("replacement ACL changed")
	}
	if _, n := grantACL(t, dest, f.sid); n != 0 {
		t.Fatal("the moved folder kept the permission")
	}
}

// The same with nothing left at the old path.
func TestGrantRevocationFollowsARenamedWorkspace(t *testing.T) {
	f := newGrantFixture(t)
	if err := f.prepare(); err != nil {
		t.Fatal(err)
	}
	dest := f.p.Writable + "-renamed"
	if err := os.Rename(f.p.Writable, dest); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dest) })
	if err := f.box.RevokeWorkspace(f.p.Writable); err != nil {
		t.Fatal(err)
	}
	if _, n := grantACL(t, dest, f.sid); n != 0 {
		t.Fatal("the renamed workspace kept the permission")
	}
}

// A permission that can't be taken off (its folder is on a disk that isn't
// here) stays recorded, is reported once, and can't come back to life: the
// workspace path gets a profile with a new identity.
func TestGrantOrphanIsNeverRevived(t *testing.T) {
	f := newGrantFixture(t)
	lost := grantRecord{Profile: f.name, SID: f.sid.String(), Path: f.p.Writable, Rights: "M",
		Identity: folderIdentity{Volume: 0xdeadbeef, Index: 42}}
	if err := f.box.record(lost, "applied"); err != nil {
		t.Fatal(err)
	}
	if err := f.box.RevokeWorkspace(f.p.Writable); !errors.Is(err, errReplaced) || !strings.Contains(err.Error(), "orphaned") {
		t.Fatalf("missing orphan report: %v", err)
	}
	if err := f.box.readGrants(); err != nil {
		t.Fatal(err)
	}
	if f.box.grantState(lost.key()) != "orphaned" {
		t.Fatal("orphan lost on replay")
	}
	name := f.box.profileName(f.p.Writable)
	if name == f.name || profileBase(name) != f.name {
		t.Fatalf("profile %q after %q", name, f.name)
	}
	if err := f.prepare(); err != nil {
		t.Fatal(err)
	}
	sid, err := profileSID(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, n := grantACL(t, f.p.Writable, sid); n == 0 {
		t.Fatal("no grant for the new profile")
	}
	if _, n := grantACL(t, f.p.Writable, f.sid); n != 0 {
		t.Fatal("the old identity was granted again")
	}
	if err := f.box.RevokeWorkspace(f.p.Writable); err != nil {
		t.Fatalf("second removal: %v", err)
	}
	if _, n := grantACL(t, f.p.Writable, sid); n != 0 {
		t.Fatal("the new profile's grant was left behind")
	}
}

func TestProfileGenerations(t *testing.T) {
	for name, want := range map[string]string{
		"gubern.ws.0a1b": "gubern.ws.0a1b", "gubern.ws.0a1b.g1": "gubern.ws.0a1b", "gubern.ws.0a1b.g12": "gubern.ws.0a1b",
		"gubern.ws.0a1b.g0": "gubern.ws.0a1b.g0", "gubern.ws.0a1b.g01": "gubern.ws.0a1b.g01", "gubern.ws.0a1b.gx": "gubern.ws.0a1b.gx",
	} {
		if got := profileBase(name); got != want {
			t.Errorf("profileBase(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestPathLocksOnlyWaitForOverlap(t *testing.T) {
	var l pathLocks
	release := l.lock(`C:\a\b`)
	l.lock(`C:\a\bc`)() // a sibling with the same prefix doesn't wait
	l.lock(`D:\a\b`)()
	for _, p := range []string{`C:\A`, `c:\a\b`, `\\?\C:\a\b\c`} {
		got := make(chan struct{})
		go func() { l.lock(p)(); close(got) }()
		select {
		case <-got:
			t.Errorf("%s didn't wait", p)
		case <-time.After(50 * time.Millisecond):
		}
	}
	release()
	l.lock(`C:\`)() // everything on the volume: waits for, then follows, the rest
	if len(l.queue) != 0 {
		t.Errorf("%d waiters left", len(l.queue))
	}
}

func TestGrantRejectsLinkInsideWritableRoot(t *testing.T) {
	f := newGrantFixture(t)
	outside := filepath.Clean(t.TempDir())
	before := fgSDDL(t, outside)
	link := filepath.Join(f.p.Writable, "read-link")
	fgJunction(t, link, outside)
	f.p.ReadPaths = []string{strings.ToUpper(link)}
	if err := f.prepare(); err == nil || !strings.Contains(err.Error(), "writable") {
		t.Fatalf("read link in workspace: %v", err)
	}
	// Another profile must see the same root, even through a parent alias.
	alias := filepath.Join(t.TempDir(), "alias")
	fgJunction(t, alias, f.p.Writable)
	g := newGrantFixture(t)
	g.box = f.box
	g.p.ReadPaths = []string{filepath.Join(alias, "read-link")}
	if err := g.prepare(); err == nil || !strings.Contains(err.Error(), "writable") {
		t.Fatalf("aliased read link: %v", err)
	}
	g.p.ReadPaths = nil
	g.program = link
	if err := g.prepare(); err == nil {
		t.Fatal("accepted program junction in writable root")
	}
	if fgSDDL(t, outside) != before {
		t.Fatal("unexpected grant")
	}
}

func TestGrantSlowFirstProfileDoesNotBlockAnother(t *testing.T) {
	f, g := newGrantFixture(t), newGrantFixture(t)
	g.box = f.box
	started, release := make(chan struct{}), make(chan struct{})
	first, second := make(chan error, 1), make(chan error, 1)
	f.box.grantACL = func(path, sid, rights string) error {
		if strings.EqualFold(grantPath(path), f.p.Dir) {
			close(started)
			<-release
		}
		return grantFolderACL(path, sid, rights)
	}
	go func() { first <- f.prepare() }()
	select {
	case <-started:
	case err := <-first:
		t.Fatalf("first grant never started: %v", err)
	case <-time.After(20 * time.Second):
		close(release)
		<-first
		t.Fatal("first grant timed out")
	}
	go func() { second <- g.prepare() }()
	select {
	case err := <-second:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(20 * time.Second):
		t.Error("second profile blocked by the first grant")
		close(release)
		<-first
		<-second
		return
	}
	close(release)
	if err := <-first; err != nil {
		t.Error(err)
	}
}

func TestGrantJournalProtectsExistingFile(t *testing.T) {
	f := newGrantFixture(t)
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	for _, write := range []bool{false, true} {
		path := filepath.Join(t.TempDir(), "journal")
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		f.box.journal = path
		if write {
			file, err := openGrantJournal(path, true)
			if err != nil {
				t.Fatal(err)
			}
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
		} else if err := f.box.readGrants(); err != nil {
			t.Fatal(err)
		}
		rest, count := grantACL(t, path, user.User.Sid)
		if count != 1 || len(rest) != 0 || !strings.Contains(fgSDDL(t, path), "D:P") {
			t.Fatalf("DACL repair failed (write=%v)", write)
		}
	}
}

func TestGrantJournalRefusesLinks(t *testing.T) {
	for _, tc := range []struct {
		name     string
		makeLink func(string, string) error
	}{
		{"hard-link", os.Link}, {"symlink", os.Symlink},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGrantFixture(t)
			target := filepath.Join(t.TempDir(), "target")
			if err := os.WriteFile(target, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if err := tc.makeLink(target, f.box.journal); err != nil {
				t.Skipf("link unavailable: %v", err)
			}
			before := fgSDDL(t, target)
			if err := f.box.readGrants(); err == nil {
				t.Error("read linked journal")
			}
			if file, err := openGrantJournal(f.box.journal, true); err == nil {
				_ = file.Close()
				t.Error("opened linked journal for writing")
			}
			if fgSDDL(t, target) != before {
				t.Fatal("journal link changed target ACL")
			}
		})
	}
}

func TestGrantConcurrentSharedFolders(t *testing.T) {
	f, g := newGrantFixture(t), newGrantFixture(t)
	g.box = f.box
	g.p.Home = f.p.Home
	g.p.ReadPaths = f.p.ReadPaths
	g.program = f.program
	var err error
	g.sid, err = profileSID(g.box.profileName(g.p.Dir))
	if err != nil {
		t.Fatal(err)
	}
	shared := []string{f.p.Home, f.p.ReadPaths[0], f.program}
	// Compare every ACE byte. Windows can change the auto-inheritance
	// flag when applying icacls to a freshly created directory.
	before := map[string][]byte{}
	for _, dir := range shared {
		before[dir], _ = grantACL(t, dir, nil)
	}
	both := func(fn func(grantFixture) error) {
		results := make(chan error, 2)
		for _, fixture := range []*grantFixture{f, g} {
			go func() { results <- fn(*fixture) }()
		}
		if err := errors.Join(<-results, <-results); err != nil {
			t.Fatal(err)
		}
	}
	both(grantFixture.prepare)
	for _, dir := range shared {
		for _, sid := range []*windows.SID{f.sid, g.sid} {
			if _, n := grantACL(t, dir, sid); n == 0 {
				t.Fatalf("missing grant on %s", dir)
			}
		}
	}
	both(func(f grantFixture) error { return f.box.RevokeWorkspace(f.p.Dir) })
	for _, dir := range shared {
		if got, _ := grantACL(t, dir, nil); !bytes.Equal(got, before[dir]) {
			t.Errorf("shared folder ACL changed on %s", dir)
		}
	}
}

// A command of a run that was going when its workspace was removed must not
// get the folder permission back.
func TestRetiredWorkspaceStaysClosed(t *testing.T) {
	f := newGrantFixture(t)
	if err := f.prepare(); err != nil {
		t.Fatal(err)
	}
	if err := f.box.RetireWorkspace(f.p.Writable); err != nil {
		t.Fatal(err)
	}
	if err := f.prepare(); !errors.Is(err, ErrWorkspaceRemoved) {
		t.Fatalf("a command in a removed workspace: %v", err)
	}
	if _, n := grantACL(t, f.p.Writable, f.sid); n != 0 {
		t.Fatal("the removed workspace has a permission again")
	}
	f.box.AdmitWorkspace(f.p.Writable)
	if err := f.prepare(); err != nil {
		t.Fatalf("registered again: %v", err)
	}
}

// Commands racing the removal: whichever order they land in, nothing is left.
func TestRetireRacesCommands(t *testing.T) {
	f := newGrantFixture(t)
	for range 10 {
		f.box.AdmitWorkspace(f.p.Writable)
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				if err := f.prepare(); err != nil && !errors.Is(err, ErrWorkspaceRemoved) {
					t.Error(err)
				}
			})
		}
		wg.Go(func() {
			if err := f.box.RetireWorkspace(f.p.Writable); err != nil {
				t.Error(err)
			}
		})
		wg.Wait()
		if _, n := grantACL(t, f.p.Writable, f.sid); n != 0 {
			t.Fatalf("%d entries left after the removal", n)
		}
	}
}
