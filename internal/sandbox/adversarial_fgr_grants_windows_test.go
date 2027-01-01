//go:build windows

package sandbox

// Scoped re-review of the final-gate fixes (2026-12-14), sandbox lane (FG-1,
// FG-2, FG-9b, FG-11, FG-12). A test that shows a real problem fails with
// "FINDING:"; a TestFGR_ test that passes confirms a fix or records a
// measured limit. Only folders made by these tests are touched.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func fgrRecordLine(t *testing.T, r grantRecord) []byte {
	t.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}

func fgrRecord(i int, state string) grantRecord {
	return grantRecord{
		Profile: fmt.Sprintf("gubern.fgr-test.%04d", i), SID: "S-1-15-2-1-2-3-4-5-6-7",
		Path: fmt.Sprintf(`C:\fgr-test-nonexistent\%d`, i), Rights: "M",
		Identity: folderIdentity{Volume: 7, Index: uint64(i)}, State: state, Time: time.Now().UTC(),
	}
}

func fgrJournal(t *testing.T, content []byte) Config {
	t.Helper()
	log := filepath.Join(t.TempDir(), "appcontainer-grants.log")
	if err := os.WriteFile(log+".jsonl", content, 0o600); err != nil {
		t.Fatal(err)
	}
	return Config{Windows: "appcontainer", GrantLog: log, Limits: DefaultLimits}
}

// FG-1: a crash while the last record was being written, at every byte.
// Auto mode must keep the AppContainer (never "none", never silently the
// Job Object), the strict modes must refuse a torn tail, and the repair
// done by the next write must keep every complete earlier line.
func TestFGR_TornJournalAtEveryByte(t *testing.T) {
	var head []byte
	for i := 1; i <= 2; i++ {
		head = append(head, fgrRecordLine(t, fgrRecord(i, "applied"))...)
	}
	last := fgrRecordLine(t, fgrRecord(3, "applied"))
	for k := 0; k <= len(last); k++ {
		content := append(bytes.Clone(head), last[:k]...)
		cfg := fgrJournal(t, content)
		cfg.Mode = ModeAuto
		// newPlatform is what New calls first; New adds only Info(), which
		// shells out to PowerShell (about a second a call). The cut points
		// are all swept here, and New itself is exercised in the variants.
		box, err := newPlatform(cfg)
		if err != nil || box == nil {
			t.Fatalf("FINDING: auto mode failed to start with a journal cut at byte %d of %d: %v", k, len(last), err)
		}
		if _, ok := box.(*appContainerSandbox); !ok {
			t.Fatalf("FINDING: auto mode with a journal cut at byte %d of %d runs with %T, not the AppContainer", k, len(last), box)
		}
		s := box.(*appContainerSandbox)
		// Another write, as the next Prepare would make.
		if err := s.record(fgrRecord(9, "applied"), "applied"); err != nil {
			t.Fatalf("FINDING: next write after a journal cut at byte %d failed: %v", k, err)
		}
		after, err := os.ReadFile(cfg.GrantLog + ".jsonl")
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.HasPrefix(after, head) {
			t.Fatalf("FINDING: repair after a journal cut at byte %d changed or dropped complete records:\n%q", k, after)
		}
		complete := k >= len(last)-1 // the JSON is whole, only the newline may be missing
		lines := bytes.Split(bytes.TrimSuffix(after, []byte("\n")), []byte("\n"))
		wantLines := 3 // two complete, plus the new one
		if complete {
			wantLines = 4 // the cut-off record was complete too and must survive
		}
		if len(lines) != wantLines {
			t.Fatalf("FINDING: after a cut at byte %d (complete=%v) the journal has %d lines, want %d:\n%q", k, complete, len(lines), wantLines, after)
		}
		for i, l := range lines {
			if !json.Valid(l) {
				t.Fatalf("FINDING: line %d of the repaired journal (cut at byte %d) is not JSON: %q", i, k, l)
			}
		}
		for _, mode := range []Mode{ModeRequired, ModeIsolated} {
			strict := cfg
			strict.Mode = mode
			// Re-create the torn state: the auto run above repaired it.
			if err := os.WriteFile(cfg.GrantLog+".jsonl", content, 0o600); err != nil {
				t.Fatal(err)
			}
			_, serr := newPlatform(strict)
			torn := k > 0 && k < len(last)-1
			if torn && serr == nil {
				t.Fatalf("FINDING: %s mode started with a journal cut at byte %d of %d", mode, k, len(last))
			}
			if !torn && serr != nil {
				t.Fatalf("%s mode refused a whole journal (cut at %d of %d): %v", mode, k, len(last), serr)
			}
		}
	}
}

// FG-1: shapes a crash or a hostile writer can leave. None may give auto
// mode "no sandbox"; none may let a strict mode start.
func TestFGR_JournalTailVariants(t *testing.T) {
	head := append(fgrRecordLine(t, fgrRecord(1, "applied")), fgrRecordLine(t, fgrRecord(2, "applied"))...)
	good := fgrRecordLine(t, fgrRecord(3, "applied"))
	cases := []struct {
		name string
		tail []byte
		// what a strict mode should do
		strictRefuses bool
		// a crash (power cut, kill) can leave this; a hand edit or a
		// hostile writer is the other shape
		crash bool
	}{
		{"nul-filled tail (power cut after the size grew)", bytes.Repeat([]byte{0}, 300), true, true},
		{"torn record then NULs", append(good[:40:40], bytes.Repeat([]byte{0}, 100)...), true, true},
		{"whitespace only", []byte("   "), true, false},
		{"valid record plus garbage", append(bytes.TrimSuffix(good, []byte("\n")), []byte(`{"pro`)...), true, false},
		{"two records on one line, second torn", append(bytes.TrimSuffix(good, []byte("\n")), good[:20]...), true, false},
		{"string fragment", []byte(`"abc`), true, false},
		{"array fragment", []byte(`[1,2`), true, false},
		{"crlf complete record", append(bytes.TrimSuffix(good, []byte("\n")), '\r', '\n'), false, false},
		{"valid record then spaces", append(bytes.TrimSuffix(good, []byte("\n")), ' ', ' '), false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			content := append(bytes.Clone(head), c.tail...)
			cfg := fgrJournal(t, content)
			cfg.Mode = ModeAuto
			box, info, err := New(cfg)
			if err == nil && box == nil {
				t.Fatalf("FINDING: auto mode started with no sandbox for tail %q (reason %q)", c.name, info.Reason)
			}
			if err != nil {
				t.Logf("auto mode refuses to start: %v", err)
				return
			}
			t.Logf("auto mode adapter %q level %q reason %q", info.Adapter, info.Level, info.Reason)
			if info.Adapter != "appcontainer" && c.crash {
				t.Errorf("FINDING: auto mode with windows: appcontainer degraded to %q (no file or network isolation) for a tail a crash can leave: %q (%s)", info.Adapter, c.name, info.Reason)
			} else if info.Adapter != "appcontainer" {
				t.Logf("observed (hand edit or hostile writer): auto mode degraded to %q for %q", info.Adapter, c.name)
			}
			for _, mode := range []Mode{ModeRequired, ModeIsolated} {
				strict := cfg
				strict.Mode = mode
				if err := os.WriteFile(cfg.GrantLog+".jsonl", content, 0o600); err != nil {
					t.Fatal(err)
				}
				_, _, serr := New(strict)
				if c.strictRefuses && serr == nil {
					t.Errorf("FINDING: %s mode started with a damaged journal (%s)", mode, c.name)
				}
				if !c.strictRefuses && serr != nil {
					t.Errorf("%s mode refused a harmless journal (%s): %v", mode, c.name, serr)
				}
			}
		})
	}
}

// FG-1: a malformed (not torn) line in the middle of the journal, by anyone
// who can write the journal's folder. Auto mode now falls back to the Job
// Object, so this is a downgrade from file isolation to containment. It is
// recorded, and it must never be "none".
func TestFGR_MalformedMiddleLineInAutoMode(t *testing.T) {
	content := append(fgrRecordLine(t, fgrRecord(1, "applied")), []byte("garbage\n")...)
	content = append(content, fgrRecordLine(t, fgrRecord(2, "applied"))...)
	cfg := fgrJournal(t, content)
	cfg.Mode = ModeAuto
	box, info, err := New(cfg)
	if err != nil {
		t.Logf("auto mode refuses: %v", err)
		return
	}
	if box == nil {
		t.Fatalf("FINDING: a malformed journal line made auto mode start with no sandbox (%s)", info.Reason)
	}
	t.Logf("observed: a malformed journal line turns auto mode with windows: appcontainer into %q (level %q, network %q); reason %q",
		info.Adapter, info.Level, info.Network, info.Reason)
	if info.Reason == "" && info.Adapter != "appcontainer" {
		t.Errorf("FINDING: the degraded adapter %q carries no Reason, so no screen can say why isolation was lost", info.Adapter)
	}
}

// FG-1 at the sandbox.go refusal: when the AppContainer cannot start in auto
// mode and the Job Object is the fallback, the Info must say it plainly.
func TestFGR_FallbackInfoIsHonest(t *testing.T) {
	content := []byte("not json at all\n")
	cfg := fgrJournal(t, content)
	cfg.Mode = ModeAuto
	box, info, err := New(cfg)
	if err != nil || box == nil {
		t.Skipf("no fallback here: %v", err)
	}
	if info.Adapter == "appcontainer" {
		t.Fatal("a garbage journal did not stop the AppContainer")
	}
	for _, n := range info.NotEnforced {
		t.Logf("not enforced: %s", n)
	}
	if info.Level == LevelIsolated {
		t.Errorf("FINDING: the fallback claims isolation: %+v", info)
	}
}

// FG-1 / FG-12: two adapters on one journal at the same time. Writers hold
// the file with a share mode that excludes other writers, so a second writer
// should fail rather than overwrite. Measures lost records and errors.
func TestFGR_TwoAdaptersOneJournal(t *testing.T) {
	cfg := fgrJournal(t, nil)
	cfg.Mode = ModeAuto
	var boxes [2]*appContainerSandbox
	for i := range boxes {
		b, info, err := New(cfg)
		if err != nil || info.Adapter != "appcontainer" {
			t.Skipf("no AppContainer: %v %+v", err, info)
		}
		boxes[i] = b.(*appContainerSandbox)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	okCount, errCount := 0, 0
	for i := range boxes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 60 {
				err := boxes[i].record(fgrRecord(i*1000+j, "applied"), "applied")
				mu.Lock()
				if err != nil {
					errCount++
				} else {
					okCount++
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	data, err := os.ReadFile(cfg.GrantLog + ".jsonl")
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSuffix(data, []byte("\n")), []byte("\n"))
	for _, l := range lines {
		if !json.Valid(l) {
			t.Fatalf("FINDING: concurrent writers left a damaged journal line: %q", l)
		}
	}
	t.Logf("two adapters, 120 writes: %d succeeded, %d failed (sharing), %d lines in the journal", okCount, errCount, len(lines))
	if len(lines) != okCount {
		t.Errorf("FINDING: %d writes reported success but the journal has %d lines (a successful record was overwritten)", okCount, len(lines))
	}
	if errCount > 0 {
		t.Logf("observed: %d of 120 concurrent record() calls from a second adapter instance failed instead of waiting (Prepare would fail)", errCount)
	}
}

// FG-12: a hard link to some other file must be refused BEFORE the DACL is
// touched (so the target's own DACL stays), a directory in its place too.
func TestFGR_JournalLinkRefusedBeforeDACLChange(t *testing.T) {
	dir := filepath.Clean(t.TempDir())
	target := filepath.Join(dir, "other-file")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("icacls", target, "/grant", "*S-1-5-32-545:(R)", "/q").CombinedOutput(); err != nil {
		t.Skipf("icacls: %v %s", err, out)
	}
	before := fgSDDL(t, target)
	log := filepath.Join(dir, "grants.log")
	if err := os.Link(target, log+".jsonl"); err != nil {
		t.Skipf("no hard link: %v", err)
	}
	for _, mode := range []Mode{ModeAuto, ModeRequired, ModeIsolated} {
		cfg := Config{Mode: mode, Windows: "appcontainer", GrantLog: log, Limits: DefaultLimits}
		_, info, err := New(cfg)
		t.Logf("mode %s: err=%v adapter=%q", mode, err, info.Adapter)
		if err == nil && info.Adapter == "appcontainer" {
			t.Errorf("FINDING: %s mode started the AppContainer with a hard-linked journal", mode)
		}
	}
	if got := fgSDDL(t, target); got != before {
		t.Errorf("FINDING: opening a hard-linked journal changed the other name's DACL:\n before %s\n after  %s", before, got)
	}
	// A directory at the journal's name.
	_ = os.Remove(log + ".jsonl")
	if err := os.Mkdir(log+".jsonl", 0o700); err != nil {
		t.Fatal(err)
	}
	if _, info, err := New(Config{Mode: ModeRequired, Windows: "appcontainer", GrantLog: log, Limits: DefaultLimits}); err == nil {
		t.Errorf("FINDING: required mode started with a directory as journal (%+v)", info)
	}
	// A junction at the journal's name (to a folder).
	_ = os.Remove(log + ".jsonl")
	fgJunction(t, log+".jsonl", dir)
	if _, info, err := New(Config{Mode: ModeRequired, Windows: "appcontainer", GrantLog: log, Limits: DefaultLimits}); err == nil {
		t.Errorf("FINDING: required mode started with a junction as journal (%+v)", info)
	}
}

// FG-12: after normal use the journal is protected and owned by the account
// only, whatever it inherited.
func TestFGR_JournalDACLAfterUse(t *testing.T) {
	f := newGrantFixture(t)
	if err := f.prepare(); err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	rest, n := grantACL(t, f.box.journal, user.User.Sid)
	if n != 1 || len(rest) != 0 || !strings.Contains(fgSDDL(t, f.box.journal), "D:P") {
		t.Errorf("FINDING: journal DACL after use: %s", fgSDDL(t, f.box.journal))
	}
}

// FG-2 (highest value): the check is made by handle, but icacls then runs on
// the path string. Hold Prepare at that point and try to swap an ANCESTOR of
// the workspace for a junction to a folder that has the same relative name.
func TestFGR_AncestorSwapWhileGrantRuns(t *testing.T) {
	f := newGrantFixture(t)
	base := filepath.Clean(t.TempDir())
	outer := filepath.Join(base, "outer")
	inner := filepath.Join(outer, "a", "inner")
	if err := os.MkdirAll(inner, 0o700); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Clean(t.TempDir())
	if err := os.MkdirAll(filepath.Join(victim, "inner"), 0o700); err != nil {
		t.Fatal(err)
	}
	sid, err := profileSID(f.box.profileName(inner))
	if err != nil {
		t.Fatal(err)
	}
	paused, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	orig := f.box.grantACL
	f.box.grantACL = func(target, sid, rights string) error {
		if rights == "M" && strings.EqualFold(grantPath(target), inner) {
			once.Do(func() { close(paused); <-release })
		}
		return orig(target, sid, rights)
	}
	p := f.p
	p.Writable, p.Dir = inner, inner
	p.Home = filepath.Clean(t.TempDir())
	p.ReadPaths = nil
	g := *f
	g.p = p
	done := make(chan error, 1)
	go func() { done <- g.prepare() }()
	select {
	case <-paused:
	case err := <-done:
		t.Fatalf("grant never reached the hook: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("grant did not start")
	}
	t.Cleanup(func() { _ = f.box.RevokeWorkspace(inner) })
	moved := filepath.Join(outer, "a2")
	renameErr := os.Rename(filepath.Join(outer, "a"), moved)
	if renameErr != nil {
		t.Logf("confirmed: renaming an ancestor of the folder being granted is refused while the grant runs: %v", renameErr)
	} else {
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(outer, "a"), victim).CombinedOutput(); err != nil {
			t.Logf("rename worked but no junction: %v %s", err, out)
		}
	}
	close(release)
	if err := <-done; err != nil {
		t.Logf("prepare result: %v", err)
	}
	if _, n := grantACL(t, filepath.Join(victim, "inner"), sid); n > 0 {
		t.Errorf("FINDING: an ancestor of the workspace was swapped for a junction while the grant ran, and icacls (run on the path) granted Modify to the workspace's AppContainer on %s, outside the workspace (rename error: %v)", filepath.Join(victim, "inner"), renameErr)
	}
}

// FG-2: the same window for a read-only link target (RX).
func TestFGR_ReadLinkTargetSwapWhileGrantRuns(t *testing.T) {
	f := newGrantFixture(t)
	owner := filepath.Clean(t.TempDir())
	target := filepath.Join(owner, "toolchain", "v1")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	other := filepath.Clean(t.TempDir())
	if err := os.MkdirAll(filepath.Join(other, "v1"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(owner, "current")
	fgJunction(t, link, target)
	paused, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	orig := f.box.grantACL
	f.box.grantACL = func(t2, sid, rights string) error {
		if rights == "RX" && strings.EqualFold(grantPath(t2), target) {
			once.Do(func() { close(paused); <-release })
		}
		return orig(t2, sid, rights)
	}
	f.p.ReadPaths = []string{link}
	done := make(chan error, 1)
	go func() { done <- f.prepare() }()
	select {
	case <-paused:
	case err := <-done:
		t.Fatalf("the link's target was never granted: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("grant did not start")
	}
	renameErr := os.Rename(filepath.Join(owner, "toolchain"), filepath.Join(owner, "toolchain2"))
	if renameErr == nil {
		_ = exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(owner, "toolchain"), other).Run()
	} else {
		t.Logf("confirmed: renaming the link target's parent is refused while the grant runs: %v", renameErr)
	}
	close(release)
	<-done
	if _, n := grantACL(t, filepath.Join(other, "v1"), f.sid); n > 0 {
		t.Errorf("FINDING: swapping an ancestor of a read link's target during the grant moved the RX grant to %s", filepath.Join(other, "v1"))
	}
}

// FG-2: the spellings of the same folder must not give a second profile
// write access to a folder a command could reach, and nothing may leave an
// ACE outside the named folder. Verified with long, upper-case and \\?\
// spellings of a workspace.
func TestFGR_WorkspaceSpellings(t *testing.T) {
	f := newGrantFixture(t)
	ws := f.p.Writable
	spellings := map[string]string{
		"upper":    strings.ToUpper(ws),
		"extended": `\\?\` + ws,
		"dot":      filepath.Join(ws, ".", "..", filepath.Base(ws)),
	}
	for name, sp := range spellings {
		t.Run(name, func(t *testing.T) {
			p := f.p
			p.Writable, p.Dir = sp, sp
			g := *f
			g.p = p
			err := g.prepare()
			t.Logf("workspace %q: %v", sp, err)
			sid, serr := profileSID(f.box.profileName(mustAbs(t, sp)))
			if serr != nil {
				t.Fatal(serr)
			}
			t.Cleanup(func() { _ = f.box.RevokeWorkspace(sp) })
			// Whatever happened, the only folder that may carry this
			// profile's write ACE is the workspace itself.
			if _, n := grantACL(t, filepath.Dir(ws), sid); n > 0 {
				t.Errorf("FINDING: spelling %q put an ACE on the workspace's parent", sp)
			}
			if err != nil {
				return
			}
			if f.box.profileName(mustAbs(t, sp)) != f.name {
				t.Logf("observed: spelling %q maps to a second profile (%s) for the same folder", name, f.box.profileName(mustAbs(t, sp)))
			}
		})
	}
}

func mustAbs(t *testing.T, p string) string {
	t.Helper()
	a, err := filepath.Abs(p)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// FG-2 side effect: the final path must equal the spelling. A folder named
// through an 8.3 short name must either work or be refused with a clear
// message; the test measures it on whichever volumes have short names.
// grantFolder only opens the folder (it changes no ACL).
func TestFGR_ShortNamesAndSubst(t *testing.T) {
	f := newGrantFixture(t)
	probes := []string{`C:\PROGRA~1`, `C:\Users`, `S:\vortex\docs`}
	if h := os.Getenv("USERPROFILE"); h != "" {
		probes = append(probes, h)
	}
	for _, p := range probes {
		if _, err := os.Stat(p); err != nil {
			t.Logf("%s: not present (%v)", p, err)
			continue
		}
		h, target, err := f.box.grantFolder(p, "RX")
		if err == nil {
			_ = windows.CloseHandle(h)
		}
		t.Logf("grantFolder(%q, RX): target=%q err=%v", p, target, err)
		if err != nil && strings.Contains(p, "~") {
			t.Errorf("FINDING: a folder named by its 8.3 short name (%s, which exists on this host) is refused: %v. Before FG-2 it was granted. A workspace, home or read path spelled in short form (a %%TEMP%% under a long user name, RUNNER~1 on a CI runner) now fails Prepare; CI runs the sandbox tests with GUBERN_SANDBOX_REQUIRED=1 on windows-latest", p, err)
		}
	}
	// A short spelling of a folder that exists on this volume, if any.
	long := filepath.Join(filepath.Clean(t.TempDir()), "a-fairly-long-folder-name")
	if err := os.Mkdir(long, 0o700); err != nil {
		t.Fatal(err)
	}
	lp, _ := windows.UTF16PtrFromString(long)
	buf := make([]uint16, 1024)
	n, err := windows.GetShortPathName(lp, &buf[0], uint32(len(buf)))
	short := ""
	if err == nil && n > 0 && int(n) < len(buf) {
		short = windows.UTF16ToString(buf[:n])
	}
	if err != nil || short == "" || strings.EqualFold(short, long) {
		t.Skipf("NOT TESTED: this volume has no 8.3 short names (short=%q err=%v)", short, err)
	}
	h, _, gerr := f.box.grantFolder(short, "RX")
	if gerr == nil {
		_ = windows.CloseHandle(h)
	}
	t.Logf("8.3 spelling %q of %q: %v", short, long, gerr)
	if gerr != nil {
		t.Errorf("FINDING: a folder named by its 8.3 short name is refused (%v); RUNNER~1-style temp paths on a CI runner or a profile path in short form can't be used as a workspace", gerr)
	}
}

// FG-2: a chain of links, and a link whose target is a link, must fail
// closed; one direct link outside every writable root must work.
func TestFGR_LinkChainsAndTargetsInsideWritableRoots(t *testing.T) {
	f := newGrantFixture(t)
	owner := filepath.Clean(t.TempDir())
	actual := filepath.Join(owner, "real")
	if err := os.Mkdir(actual, 0o700); err != nil {
		t.Fatal(err)
	}
	l1 := filepath.Join(owner, "l1")
	l2 := filepath.Join(owner, "l2")
	fgJunction(t, l1, actual)
	fgJunction(t, l2, l1)
	h, tgt, err := f.box.grantFolder(l1, "RX")
	if err != nil {
		t.Errorf("a direct owner link was refused: %v", err)
	} else {
		_ = windows.CloseHandle(h)
		t.Logf("direct link -> %s", tgt)
	}
	if h, tgt, err := f.box.grantFolder(l2, "RX"); err == nil {
		_ = windows.CloseHandle(h)
		t.Logf("chained link -> %s (followed one hop; the target must be the plain folder)", tgt)
		if got := grantPath(tgt); !strings.EqualFold(got, actual) && !strings.EqualFold(got, l1) {
			t.Errorf("unexpected chained target %s", tgt)
		}
	} else {
		t.Logf("chained link refused: %v", err)
	}
	// A link outside every writable root whose TARGET is inside this
	// profile's workspace: another profile would get RX on it.
	if err := f.prepare(); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(f.p.Writable, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	lw := filepath.Join(owner, "into-workspace")
	fgJunction(t, lw, sub)
	h, tgt, err = f.box.grantFolder(lw, "RX")
	if err == nil {
		_ = windows.CloseHandle(h)
		t.Logf("observed: an owner link outside every writable root, whose target is inside a workspace, is followed -> %s (another profile would get RX on that workspace folder; the owner chose the link)", tgt)
	} else {
		t.Logf("link into a workspace refused: %v", err)
	}
	// A WRITABLE grant must never follow a link, even one the owner made.
	if h, _, err := f.box.grantFolder(l1, "M"); err == nil {
		_ = windows.CloseHandle(h)
		t.Errorf("FINDING: a writable grant followed a link (%s)", l1)
	}
}

// FG-9b: an orphaned record. The old object keeps its ACE, and the SID is
// derived from the workspace path, so re-registering the workspace re-creates
// the same profile: the stale ACE would be live again on the moved folder.
func TestFGR_OrphanedAceIsLiveAgainAfterReRegistration(t *testing.T) {
	f := newGrantFixture(t)
	ws := f.p.Writable
	if err := f.prepare(); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(filepath.Clean(t.TempDir()), "old-workspace")
	if err := os.Rename(ws, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	// The moved folder is found by its identity and its ACE taken off. Before
	// the fix it was only reported as orphaned and kept the ACE.
	if err := f.box.RevokeWorkspace(ws); err != nil {
		t.Fatalf("revoke after the folder moved: %v", err)
	}
	if _, n := grantACL(t, moved, f.sid); n != 0 {
		t.Errorf("FINDING: the moved folder keeps %d ACE(s) after the revoke", n)
	}
	// Register the same workspace again.
	if err := f.prepare(); err != nil {
		t.Fatalf("second Prepare: %v", err)
	}
	sid2, err := profileSID(f.box.profileName(ws))
	if err != nil {
		t.Fatal(err)
	}
	if _, n := grantACL(t, moved, sid2); n > 0 && sid2.Equals(f.sid) {
		t.Errorf("FINDING: after an orphaned grant, registering the same workspace path again re-creates the same AppContainer SID, so the ACE left on %s (Modify) is live for the new profile; the adapter reports the orphan only at start-up and never removes or neutralises it", moved)
	}
	_ = f.box.RevokeWorkspace(ws)
}

func aceCount(t *testing.T, dir string, sid *windows.SID) int {
	t.Helper()
	_, n := grantACL(t, dir, sid)
	return n
}

// FG-11: icacls on an outer workspace propagates (OI)(CI) into the inner
// workspace and rewrites its DACL, while revoking the inner workspace
// edits that same DACL. The folder lock is per exact object, so this is a
// lost-update candidate: a stale ACE after the revoke is a FINDING.
func TestFGR_InheritancePropagationRacesInnerRevoke(t *testing.T) {
	f := newGrantFixture(t)
	outer := f.p.Writable
	inner := filepath.Join(outer, "inner")
	if err := os.Mkdir(inner, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := range 1500 {
		if err := os.WriteFile(filepath.Join(outer, fmt.Sprintf("f%05d", i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 300 {
		if err := os.WriteFile(filepath.Join(inner, fmt.Sprintf("g%05d", i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	innerSID, err := profileSID(f.box.profileName(inner))
	if err != nil {
		t.Fatal(err)
	}
	prep := func(ws string) error {
		p := f.p
		p.Writable, p.Dir = ws, ws
		p.Home = filepath.Join(ws, ".gubern-home")
		g := *f
		g.p = p
		return g.prepare()
	}
	t.Cleanup(func() { _ = f.box.RevokeWorkspace(inner) })
	rng := rand.New(rand.NewSource(1))
	const attempts = 20
	stale := 0
	for a := range attempts {
		if err := prep(inner); err != nil {
			t.Fatalf("inner prepare: %v", err)
		}
		if aceCount(t, inner, innerSID) == 0 {
			t.Fatal("inner has no grant")
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); _ = prep(outer) }()
		time.Sleep(time.Duration(rng.Intn(500)) * time.Millisecond)
		go func() { defer wg.Done(); _ = f.box.RevokeWorkspace(inner) }()
		wg.Wait()
		n := aceCount(t, inner, innerSID)
		files := 0
		if n == 0 {
			// A child file with a stale ACE counts too.
			files = aceCount(t, filepath.Join(inner, "g00000"), innerSID)
		}
		if n > 0 || files > 0 {
			stale++
			t.Logf("attempt %d: stale ACEs after revoke: folder=%d child=%d", a, n, files)
		}
		_ = f.box.RevokeWorkspace(outer)
		_ = f.box.RevokeWorkspace(inner)
	}
	t.Logf("%d attempts, %d with a stale ACE", attempts, stale)
	if stale > 0 {
		t.Errorf("FINDING: %d of %d runs left the inner workspace's AppContainer ACE behind after RevokeWorkspace when an outer workspace's grant was propagating at the same time (lost update between icacls inheritance and the per-folder lock)", stale, attempts)
	}
}

// FG-11: both directions of the nested case. The outer workspace's revoke
// removes its inherited ACE from every child (inner included) while the
// inner workspace's revoke removes its own explicit ACE from inner.
func TestFGR_ConcurrentRevokeOuterAndInner(t *testing.T) {
	f := newGrantFixture(t)
	outer := f.p.Writable
	inner := filepath.Join(outer, "inner")
	if err := os.Mkdir(inner, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := range 1500 {
		if err := os.WriteFile(filepath.Join(outer, fmt.Sprintf("f%05d", i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 300 {
		if err := os.WriteFile(filepath.Join(inner, fmt.Sprintf("g%05d", i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	innerSID, err := profileSID(f.box.profileName(inner))
	if err != nil {
		t.Fatal(err)
	}
	prep := func(ws string) error {
		p := f.p
		p.Writable, p.Dir = ws, ws
		p.Home = filepath.Join(ws, ".gubern-home")
		g := *f
		g.p = p
		return g.prepare()
	}
	t.Cleanup(func() { _ = f.box.RevokeWorkspace(inner) })
	rng := rand.New(rand.NewSource(2))
	stale, missing := 0, 0
	const attempts = 20
	for a := range attempts {
		if err := prep(outer); err != nil {
			t.Fatal(err)
		}
		if err := prep(inner); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); _ = f.box.RevokeWorkspace(outer) }()
		time.Sleep(time.Duration(rng.Intn(400)) * time.Millisecond)
		go func() { defer wg.Done(); _ = f.box.RevokeWorkspace(inner) }()
		wg.Wait()
		n := aceCount(t, inner, innerSID) + aceCount(t, filepath.Join(inner, "g00000"), innerSID) + aceCount(t, filepath.Join(inner, "g00299"), innerSID)
		if n > 0 {
			stale++
			t.Logf("attempt %d: %d stale inner ACEs", a, n)
		}
		outerSID, _ := profileSID(f.box.profileName(outer))
		if m := aceCount(t, inner, outerSID) + aceCount(t, filepath.Join(inner, "g00000"), outerSID); m > 0 {
			missing++
			t.Logf("attempt %d: %d stale outer ACEs on inner", a, m)
		}
		_ = f.box.RevokeWorkspace(outer)
		_ = f.box.RevokeWorkspace(inner)
	}
	t.Logf("%d attempts: %d with a stale inner ACE, %d with a stale outer ACE on inner", attempts, stale, missing)
	if stale > 0 || missing > 0 {
		t.Errorf("FINDING: concurrent revokes of nested workspaces left stale ACEs (inner %d, outer-on-inner %d of %d runs)", stale, missing, attempts)
	}
}

// FG-11: random Prepare/Revoke storms over three profiles that share a
// program folder and a read folder. No deadlock, no lost ACE, and after a
// final sequential revoke nothing is left anywhere.
func TestFGR_ConcurrencyStormNoDeadlockNoLeftovers(t *testing.T) {
	f := newGrantFixture(t)
	shared := struct{ program, read string }{filepath.Clean(t.TempDir()), filepath.Clean(t.TempDir())}
	fx := []*grantFixture{f}
	for range 2 {
		g := newGrantFixture(t)
		g.box = f.box
		fx = append(fx, g)
	}
	sids := map[*grantFixture]*windows.SID{}
	for _, x := range fx {
		x.program = shared.program
		x.p.ReadPaths = []string{shared.read}
		sid, err := profileSID(f.box.profileName(x.p.Dir))
		if err != nil {
			t.Fatal(err)
		}
		x.sid = sid
		sids[x] = sid
	}
	before := map[string][]byte{}
	for _, d := range []string{shared.program, shared.read} {
		before[d], _ = grantACL(t, d, nil)
	}
	done := make(chan struct{})
	var errs sync.Map
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		for i, x := range fx {
			wg.Add(1)
			go func() {
				defer wg.Done()
				rng := rand.New(rand.NewSource(int64(i) + 7))
				for range 25 {
					var err error
					if rng.Intn(3) == 0 {
						err = f.box.RevokeWorkspace(x.p.Dir)
					} else {
						err = x.prepare()
					}
					if err != nil {
						errs.Store(fmt.Sprint(err), true)
					}
				}
			}()
		}
		wg.Wait()
	}()
	select {
	case <-done:
	case <-time.After(4 * time.Minute):
		t.Fatal("FINDING: Prepare/Revoke storm over shared folders did not finish in 4 minutes (deadlock or starvation in the new locks)")
	}
	errs.Range(func(k, _ any) bool { t.Logf("operation error during the storm: %v", k); return true })
	for _, x := range fx {
		if err := f.box.RevokeWorkspace(x.p.Dir); err != nil {
			t.Errorf("final revoke: %v", err)
		}
	}
	for _, x := range fx {
		for _, d := range []string{shared.program, shared.read, x.p.Dir, x.p.Home} {
			if n := aceCount(t, d, sids[x]); n > 0 {
				t.Errorf("FINDING: %d ACE(s) of profile %s remain on %s after the final revoke", n, x.name, d)
			}
		}
	}
	for d, b := range before {
		if got, _ := grantACL(t, d, nil); !bytes.Equal(got, b) {
			t.Errorf("FINDING: the shared folder %s has changed ACEs after every profile was revoked", d)
		}
	}
	if err := f.box.readGrants(); err != nil {
		t.Fatalf("the journal is unreadable after the storm: %v", err)
	}
	for _, x := range fx {
		if left := f.box.records(f.box.profileName(x.p.Dir)); len(left) != 0 {
			t.Errorf("FINDING: %d journal records still live for %s after a full revoke: %+v", len(left), x.p.Dir, left)
		}
	}
}

// FG-11: Revoke while the same profile's Prepare is paused inside icacls must
// wait for it (same profile lock) and leave nothing behind.
func TestFGR_RevokeDuringPrepareWaitsThenCleans(t *testing.T) {
	f := newGrantFixture(t)
	paused, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	orig := f.box.grantACL
	f.box.grantACL = func(target, sid, rights string) error {
		if rights == "M" && strings.EqualFold(grantPath(target), f.p.Dir) {
			once.Do(func() { close(paused); <-release })
		}
		return orig(target, sid, rights)
	}
	prepDone := make(chan error, 1)
	go func() { prepDone <- f.prepare() }()
	<-paused
	revDone := make(chan error, 1)
	go func() { revDone <- f.box.RevokeWorkspace(f.p.Dir) }()
	select {
	case err := <-revDone:
		t.Fatalf("FINDING: RevokeWorkspace returned (%v) while the same profile's Prepare was still granting", err)
	case <-time.After(1500 * time.Millisecond):
	}
	close(release)
	if err := <-prepDone; err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if err := <-revDone; err != nil {
		t.Fatalf("revoke: %v", err)
	}
	for _, d := range []string{f.p.Dir, f.p.Home, f.p.ReadPaths[0], f.program} {
		if n := aceCount(t, d, f.sid); n > 0 {
			t.Errorf("FINDING: %d ACE(s) left on %s after revoke-during-prepare", n, d)
		}
	}
	if err := f.box.readGrants(); err != nil {
		t.Fatal(err)
	}
	if left := f.box.records(f.name); len(left) != 0 {
		t.Errorf("FINDING: records remain after revoke-during-prepare: %+v", left)
	}
}

var _ = errors.New

// FG-2 side effect: a read-only grant for a folder that is reached through a
// junction in an ANCESTOR (scoop's "current" folder, a toolchain's "latest"
// link) is refused, though the owner made that junction and no workspace can
// write it. The leaf-link case is supported, the ancestor case is not, and
// the program's own folder (filepath.Dir(cmd.Path)) is such a path whenever a
// command is started from <toolchain>\current\bin.
func TestFGR_ReadGrantThroughOwnersAncestorJunction(t *testing.T) {
	f := newGrantFixture(t)
	owner := filepath.Clean(t.TempDir())
	if err := os.MkdirAll(filepath.Join(owner, "v1", "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	fgJunction(t, filepath.Join(owner, "current"), filepath.Join(owner, "v1"))
	h, target, err := f.box.grantFolder(filepath.Join(owner, "current"), "RX")
	if err != nil {
		t.Errorf("a direct owner link is refused: %v", err)
	} else {
		_ = windows.CloseHandle(h)
		t.Logf("leaf junction .\\current -> %s", target)
	}
	h, target, err = f.box.grantFolder(filepath.Join(owner, "current", "bin"), "RX")
	if err == nil {
		_ = windows.CloseHandle(h)
		t.Logf("ancestor junction accepted -> %s", target)
		return
	}
	t.Logf("current\\bin: %v", err)
	// The program's folder: Prepare refuses the whole command.
	f.program = filepath.Join(owner, "current", "bin")
	if perr := f.prepare(); perr != nil {
		t.Errorf("FINDING: a command whose program sits under an owner's junction (%s) can't be prepared at all: %v. Before FG-2 the folder was granted through its real path; toolchains installed with a \"current\" junction (scoop, many SDK managers) now fail every sandboxed command until the owner adds the junction's real path to read_paths", f.program, perr)
	}
}
