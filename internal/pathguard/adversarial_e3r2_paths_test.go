//go:build windows

package pathguard

// Second E3 core security review (2026-11-27): adversarial tests of the
// pathguard fix for findings F1, F2, F3 and F10. A test that shows a real
// problem FAILS with a message starting "FINDING:"; a test that confirms a
// property passes.

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// e3r2Fixture is a protected config file and state directory in a temp dir.
func e3r2Fixture(t *testing.T) (root, cfg, state string, set []string) {
	t.Helper()
	root = t.TempDir()
	state = filepath.Join(root, "state")
	if err := os.MkdirAll(state, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg = filepath.Join(root, "gubern.cue")
	if err := os.WriteFile(cfg, []byte("ORIGINAL"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "identity.db"), []byte("IDENTITY"), 0o600); err != nil {
		t.Fatal(err)
	}
	return root, cfg, state, CanonicalAll([]string{cfg, state})
}

// adminShareUNC rewrites a local drive path (D:\x\y) as \\host\D$\x\y.
func adminShareUNC(host, p string) string {
	return `\\` + host + `\` + p[:1] + `$` + p[2:]
}

// linkLocalUNCHosts returns this machine's IPv6 link-local addresses in the
// UNC literal form Windows accepts: fe80--1s8.ipv6-literal.net ("s" stands
// for the "%" of the zone index).
func linkLocalUNCHosts(t *testing.T) []string {
	t.Helper()
	ifs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []string
	for _, ifc := range ifs {
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok || n.IP.To4() != nil || !n.IP.IsLinkLocalUnicast() {
				continue
			}
			lit := strings.ReplaceAll(n.IP.String(), ":", "-")
			out = append(out, fmt.Sprintf("%ss%d.ipv6-literal.net", lit, ifc.Index))
		}
	}
	return out
}

// A UNC path through this machine's own administrative share, addressed by
// an IPv6 link-local literal with a zone index, is another name for a local
// file. isThisComputer parses the host with net.ParseIP, which rejects the
// zone ("fe80::1s8"), so the host is not recognised as this computer, and
// GetFinalPathNameByHandle keeps the UNC form, so the text compare misses it.
func TestE3R2_PathGuard_LinkLocalIPv6UNCBackToThisComputer(t *testing.T) {
	_, cfg, state, set := e3r2Fixture(t)
	hosts := linkLocalUNCHosts(t)
	if len(hosts) == 0 {
		t.Skip("no IPv6 link-local address")
	}
	reached := 0
	for _, h := range hosts {
		uncCfg := adminShareUNC(h, cfg)
		if _, err := os.Stat(uncCfg); err != nil {
			continue // SMB not reachable on this interface
		}
		reached++
		newFile := adminShareUNC(h, filepath.Join(state, "planted.db"))
		existing := adminShareUNC(h, filepath.Join(state, "identity.db"))
		stateDir := adminShareUNC(h, state)
		if CheckSpelling(uncCfg) == nil {
			t.Logf("CheckSpelling accepts %q (host not recognised as this computer)", uncCfg)
		}
		if !Covers(set, newFile) {
			// Show it is real: the write lands in the protected directory.
			werr := os.WriteFile(newFile, []byte("PLANTED"), 0o600)
			_, serr := os.Stat(filepath.Join(state, "planted.db"))
			t.Errorf("FINDING: Covers(%q) = false; a new file in the protected state dir via this machine's admin share "+
				"over an IPv6 link-local UNC literal is not protected (write err %v; file now in state dir: %v)", newFile, werr, serr == nil)
		}
		if !Covers(set, existing) {
			t.Errorf("FINDING: Covers(%q) = false for an existing protected file (identity check also missed)", existing)
		}
		if !CoversOrContains(set, filepath.Dir(stateDir)) {
			t.Errorf("FINDING: CoversOrContains(%q) = false: the folder holding protected paths can be deleted via the UNC alias", filepath.Dir(stateDir))
		}
		if !Covers(set, uncCfg) {
			t.Errorf("FINDING: Covers(%q) = false for the protected config itself", uncCfg)
		}
		break
	}
	if reached == 0 {
		t.Skip("this machine's admin share is not reachable over a link-local address")
	}
}

// Other spellings for "this computer" that Windows may resolve. Each one
// that reaches the local file must be refused or covered.
func TestE3R2_PathGuard_OtherThisComputerHostSpellings(t *testing.T) {
	_, cfg, state, set := e3r2Fixture(t)
	name, _ := os.Hostname()
	hosts := []string{"localhost.", "127.1", "0x7f000001", "2130706433", "0--ffff-7f00-1.ipv6-literal.net",
		"localhost.localdomain", strings.ToLower(name) + ".local", "LOCALHOST", "[0:0:0:0:0:0:0:1]"}
	for _, h := range hosts {
		uncCfg := adminShareUNC(h, cfg)
		if _, err := os.Stat(uncCfg); err != nil {
			continue
		}
		if !Covers(set, adminShareUNC(h, filepath.Join(state, "planted.db"))) {
			t.Errorf("FINDING: host spelling %q reaches the local admin share and a new file in the protected dir is not covered", h)
		}
	}
}

// Prefix and separator spellings beyond the first review's list.
func TestE3R2_PathGuard_DevicePrefixSpellingsRefused(t *testing.T) {
	_, cfg, _, set := e3r2Fixture(t)
	for _, p := range []string{
		`\\?\UNC\localhost\` + cfg[:1] + `$` + cfg[2:],
		`\??\` + cfg,
		`\/?/` + cfg,
		`/\?\` + cfg,
		`//?/` + filepath.ToSlash(cfg),
		`\\.\GLOBALROOT\Device\HarddiskVolume1\x`,
		strings.ReplaceAll(cfg, `\`, `/`),
		strings.Replace(cfg, `\`, `\\`, -1), // doubled separators
		strings.Replace(cfg, `\`, `\.\`, 1),
		cfg + `\.`,
		cfg + ` .:$DATA`,
		cfg + `:$DATA`,
		cfg + `::$INDEX_ALLOCATION`,
	} {
		if !Covers(set, p) {
			t.Errorf("FINDING: Covers(%q) = false", p)
		}
	}
}

// A very long path (well past MAX_PATH) whose last existing element is an
// ordinary folder INSIDE the protected state dir, reached through a
// junction. If finalPath can't open the long path, resolveExisting keeps
// the text form, which doesn't match.
func TestE3R2_PathGuard_LongPathThroughJunction(t *testing.T) {
	root, _, state, set := e3r2Fixture(t)
	sub := filepath.Join(state, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	deep := root
	for i := 0; i < 12; i++ {
		deep = filepath.Join(deep, strings.Repeat("d", 30))
	}
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Skipf("long dirs: %v", err)
	}
	j := filepath.Join(deep, "j")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", `\\?\`+j, state).CombinedOutput(); err != nil {
		// cmd may refuse long paths; try a short junction to the deep dir instead.
		t.Skipf("mklink /J long: %v %s", err, out)
	}
	p := filepath.Join(j, "sub", "planted.db")
	if len(p) < 300 {
		t.Fatalf("path not long enough: %d", len(p))
	}
	if !Covers(set, p) {
		t.Errorf("FINDING: Covers(long path %d chars through a junction into the protected dir) = false", len(p))
	}
}

// Reparse points other than junctions: a directory symlink (needs the
// symlink privilege or developer mode) and a file symlink.
func TestE3R2_PathGuard_SymlinksAndDanglingLinks(t *testing.T) {
	root, cfg, state, set := e3r2Fixture(t)
	dl := filepath.Join(root, "dirlink")
	if err := os.Symlink(state, dl); err != nil {
		t.Skipf("symlinks not available: %v", err)
	}
	fl := filepath.Join(root, "filelink.txt")
	if err := os.Symlink(cfg, fl); err != nil {
		t.Skipf("file symlink: %v", err)
	}
	// A dangling symlink that names a not-yet-existing file in state.
	dang := filepath.Join(root, "dangling.txt")
	if err := os.Symlink(filepath.Join(state, "future.db"), dang); err != nil {
		t.Skipf("dangling symlink: %v", err)
	}
	// A relative symlink chain: a -> b -> state.
	b := filepath.Join(root, "b")
	if err := os.Symlink("state", b); err != nil {
		t.Skipf("relative symlink: %v", err)
	}
	a := filepath.Join(root, "a")
	if err := os.Symlink("b", a); err != nil {
		t.Skipf("relative symlink: %v", err)
	}
	for _, p := range []string{filepath.Join(dl, "new.db"), fl, dang, filepath.Join(a, "new.db")} {
		if !Covers(set, p) {
			t.Errorf("FINDING: Covers(%q) = false through a symlink", p)
		}
	}
}

// pathguard is a check, not a lock: a junction swapped between the check
// and the write. A second process (or an approved background command) that
// flips a junction can make a checked path land in the protected directory.
// The race is run for a bounded time; any landing is the finding.
func TestE3R2_PathGuard_CheckThenWriteJunctionSwap(t *testing.T) {
	root, _, state, set := e3r2Fixture(t)
	safe := filepath.Join(root, "safe")
	if err := os.MkdirAll(safe, 0o755); err != nil {
		t.Fatal(err)
	}
	ja, jb := filepath.Join(root, "ja"), filepath.Join(root, "jb")
	for _, l := range [][2]string{{ja, safe}, {jb, state}} {
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", l[0], l[1]).CombinedOutput(); err != nil {
			t.Skipf("mklink /J: %v %s", err, out)
		}
	}
	j := filepath.Join(root, "j")
	if err := os.Rename(ja, j); err != nil {
		t.Fatal(err)
	}
	var stop atomic.Bool
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for !stop.Load() {
			// j (safe) -> ja; jb (state) -> j; j -> jb; ja -> j.
			_ = os.Rename(j, ja)
			_ = os.Rename(jb, j)
			_ = os.Rename(j, jb)
			_ = os.Rename(ja, j)
		}
	}()
	target := filepath.Join(j, "raced.db")
	landed := false
	deadline := time.Now().Add(3 * time.Second)
	checks := 0
	for time.Now().Before(deadline) && !landed {
		if Covers(set, target) {
			continue
		}
		checks++
		// R2-10 fix: callers write through WriteFile, which re-checks the
		// open handle's final path (this used os.WriteFile, the unguarded
		// pattern the finding showed).
		if err := WriteFile(set, target, []byte("RACED")); err == nil {
			if _, err := os.Stat(filepath.Join(state, "raced.db")); err == nil {
				landed = true
			}
		}
	}
	stop.Store(true)
	wg.Wait()
	if landed {
		t.Errorf("FINDING (Low): a path that passed Covers was written into the protected state dir after a junction swap "+
			"(%d passing checks before it landed). pathguard documents it is a check, not a lock; the write follows reparse points "+
			"at open time. Needs a concurrently running local process (e.g. an approved background command)", checks)
	} else {
		t.Logf("no landing in 3s (%d passing checks)", checks)
	}
	if _, err := os.Stat(filepath.Join(state, "raced.db")); errors.Is(err, os.ErrNotExist) && landed {
		t.Log("unexpected: landed but file missing")
	}
}
