package pcfiles

// E3 core security review (2026-11-27): Windows path spellings against PC
// file access's protected locations (Gubern's data dirs: never readable or
// writable from a device) and write-protected files (config, executable:
// D18). A test that shows a real problem FAILS with "FINDING:".

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func e3Spellings(p string) map[string]string {
	m := map[string]string{"upper case": strings.ToUpper(p)}
	if runtime.GOOS == "windows" {
		m[`\\?\ prefix`] = `\\?\` + p
		m[`\\.\ prefix`] = `\\.\` + p
		m["trailing dot"] = p + "."
		m["trailing space"] = p + " "
		m["::$DATA"] = p + "::$DATA"
	}
	return m
}

// A paired device must never read Gubern's own data (here audit.log in the
// protected data dir).
func TestE3_PCFiles_ProtectedDataReadThroughPathSpellings(t *testing.T) {
	f := newFixture(t, Write)
	secret := filepath.Join(f.gubern, "audit.log")
	for name, p := range e3Spellings(secret) {
		fh, _, err := f.a.OpenFile(p)
		if err != nil {
			continue
		}
		b, _ := io.ReadAll(fh)
		_ = fh.Close()
		if string(b) == "secret" {
			t.Errorf("FINDING: PC file access read Gubern's protected data dir file %s through %s (%q)", secret, name, p)
		}
	}
	// Listing the protected directory itself.
	for name, p := range e3Spellings(f.gubern) {
		if entries, _, err := f.a.List(p); err == nil && len(entries) > 0 {
			t.Errorf("FINDING: PC file access listed Gubern's protected data dir through %s (%q): %d entries", name, p, len(entries))
		}
	}
}

// The write-protected config (D18) through the same spellings.
func TestE3_PCFiles_WriteProtectedConfigThroughPathSpellings(t *testing.T) {
	f := newFixture(t, Write)
	cfg := filepath.Join(f.root, "work", "gubern.cue")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		t.Fatal(err)
	}
	f.a.SetWriteProtected([]string{cfg})
	for name, p := range e3Spellings(cfg) {
		_ = os.WriteFile(cfg, []byte("original"), 0o644)
		_, _, err := f.a.WriteFile(p, strings.NewReader("evil"), true)
		if b, _ := os.ReadFile(cfg); string(b) != "original" {
			t.Errorf("FINDING: PC file access overwrote the write-protected config through %s (%q): now %q (err %v)", name, p, b, err)
		}
	}
	// A directory junction to the protected data dir.
	if runtime.GOOS == "windows" {
		link := filepath.Join(f.root, "work", "j")
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, f.gubern).CombinedOutput(); err == nil {
			if fh, _, err := f.a.OpenFile(filepath.Join(link, "audit.log")); err == nil {
				b, _ := io.ReadAll(fh)
				_ = fh.Close()
				if string(b) == "secret" {
					t.Errorf("FINDING: PC file access read the protected data dir through a directory junction %s", link)
				}
			}
		} else {
			t.Logf("mklink /J: %v %s", err, out)
		}
	}
}
