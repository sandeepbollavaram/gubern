//go:build windows

package pathguard

// Third E3 core security review (2026-11-27): the round-2 fixes (ReadGuard,
// WriteFile's landing check, UNC mapping) against links whose stored target
// is a network path back to this computer, and against host spellings not
// tried before. A test that shows a real problem FAILS with a message
// starting "FINDING:"; a test that confirms a property passes.

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A directory symlink (developer mode or the privilege; skipped without it)
// whose stored target is the admin share of the protected folder
// (\\localhost\D$\...\state). Its final path comes back as a UNC path that
// localFromUNC must map back to the drive form, for reads and writes.
func TestE3R3_PathGuard_SymlinkToAdminShareOfProtectedDir(t *testing.T) {
	root, _, state, set := e3r2Fixture(t)
	for _, host := range []string{"localhost", "127.0.0.1"} {
		unc := adminShareUNC(host, state)
		if _, err := os.Stat(unc); err != nil {
			t.Logf("%s not reachable here (%v); skipping that host", unc, err)
			continue
		}
		link := filepath.Join(root, "ws-"+host)
		if out, err := exec.Command("cmd", "/c", "mklink", "/D", link, unc).CombinedOutput(); err != nil {
			t.Skipf("mklink /D: %v %s", err, out)
		}
		target := filepath.Join(link, "identity.db")
		if !Covers(set, target) {
			t.Errorf("FINDING: Covers(%s -> %s) = false", target, unc)
		}
		if !NewReadGuard(set).Denied(target) {
			t.Errorf("FINDING: ReadGuard lets %s (a symlink to %s) be read", target, unc)
		}
		if _, err := NewReadGuard(set).ReadFile(target); err == nil {
			t.Errorf("FINDING: ReadGuard.ReadFile read protected data through %s", unc)
		}
		if err := WriteFile(set, filepath.Join(link, "planted.db"), []byte("x")); err == nil {
			t.Errorf("FINDING: WriteFile wrote into the protected folder through a symlink to %s", unc)
		}
		if _, err := os.Stat(filepath.Join(state, "planted.db")); err == nil {
			t.Errorf("FINDING: planted.db landed in the protected folder via %s", unc)
		}
	}
}

// Host spellings for this computer that the round-2 tests didn't list.
func TestE3R3_PathGuard_MoreThisComputerHosts(t *testing.T) {
	name, _ := os.Hostname()
	for _, h := range []string{"LOCALHOST", "localhost.", "127.0.0.2", "127.255.255.254", "0.0.0.0", "[::1]",
		"0--1.ipv6-literal.net", "--1.IPV6-LITERAL.NET", "--ffff-7f00-1.ipv6-literal.net", name, name + ".", name + ".local"} {
		if !isThisComputer(trimBrackets(h)) && !isThisComputer(h) {
			t.Errorf("FINDING: %q is not recognised as this computer", h)
		}
	}
}

func trimBrackets(h string) string {
	if len(h) > 1 && h[0] == '[' && h[len(h)-1] == ']' {
		return h[1 : len(h)-1]
	}
	return h
}
