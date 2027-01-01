//go:build windows

package pathguard

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// E3 review F1/F2: spellings Windows accepts for the same file.
func TestCheckSpelling_Windows(t *testing.T) {
	refused := []string{
		`\\?\C:\x`, `\\.\C:\x`, `\??\C:\x`, `//?/C:/x`, `//./C:/x`,
		`\\?\UNC\server\share\x`, `\\.\PhysicalDrive0`,
		`C:\x\gubern.cue::$DATA`, `C:\x\gubern.cue:evil`, `C:\x:s\y`, `rel\f::$DATA`, `f:dir:evil`,
		`\\localhost\c$\x`, `\\127.0.0.1\c$\x`, `\\[::1]\c$\x`, `\\0--1.ipv6-literal.net\c$\x`,
	}
	if h, err := os.Hostname(); err == nil {
		refused = append(refused, `\\`+strings.ToUpper(h)+`\c$\x`)
	}
	for _, p := range refused {
		if err := CheckSpelling(p); !errors.Is(err, ErrSpelling) {
			t.Errorf("CheckSpelling(%q) = %v, want ErrSpelling", p, err)
		}
		if PlainAbs(p) {
			t.Errorf("PlainAbs(%q) = true", p)
		}
	}
	// "f:evil" is drive-relative (the file evil on drive F), not a stream.
	for _, p := range []string{`C:\x\y.txt`, `c:/x/y`, `rel\y`, `C:rel`, `f:evil`, `\\fileserver\share\x`} {
		if err := CheckSpelling(p); err != nil {
			t.Errorf("CheckSpelling(%q) = %v, want nil", p, err)
		}
	}
	for _, p := range []string{`C:\x`, `d:/y`} {
		if !PlainAbs(p) {
			t.Errorf("PlainAbs(%q) = false", p)
		}
	}
	for _, p := range []string{`\\fileserver\share\x`, `C:rel`, `rel`, `\x`} {
		if PlainAbs(p) {
			t.Errorf("PlainAbs(%q) = true, want false", p)
		}
	}
}

func TestCovers_WindowsSpellings(t *testing.T) {
	_, cfg, state, set := fixture(t)
	for _, p := range []string{
		strings.ToUpper(cfg), cfg + ".", cfg + " ", cfg + ". .",
		filepath.Join(state+".", "identity.db"), filepath.Join(state+" ", "identity.db"),
		cfg + "::$DATA", cfg + ":evil", `\\?\` + cfg, `\\.\` + cfg,
	} {
		if !Covers(set, p) {
			t.Errorf("Covers(%q) = false, want true", p)
		}
	}
	// 8.3 short name, when the volume makes them.
	if out, err := exec.Command("cmd", "/c", `for %I in ("`+state+`") do @echo %~sI`).Output(); err == nil {
		if sn := strings.TrimSpace(string(out)); sn != "" && !strings.EqualFold(sn, state) {
			if !Covers(set, filepath.Join(sn, "identity.db")) {
				t.Errorf("Covers(short name %q) = false", sn)
			}
		}
	}
}

func TestCovers_Junctions(t *testing.T) {
	root, _, state, set := fixture(t)
	link := filepath.Join(root, "work", "innocent")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, state).CombinedOutput(); err != nil {
		t.Skipf("mklink /J: %v %s", err, out)
	}
	for _, p := range []string{link, filepath.Join(link, "identity.db"), filepath.Join(link, "sub", "new.db")} {
		if !Covers(set, p) {
			t.Errorf("Covers(junction path %q) = false, want true", p)
		}
		if !TextCovers(set, p) {
			t.Errorf("TextCovers(junction path %q) = false: canonical form should resolve it", p)
		}
	}
	// A junction to a protected folder that doesn't exist yet.
	missing := filepath.Join(state, "later")
	if err := os.Mkdir(missing, 0o755); err != nil {
		t.Fatal(err)
	}
	dl := filepath.Join(root, "work", "dangling")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", dl, missing).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %v %s", err, out)
	}
	if err := os.Remove(missing); err != nil {
		t.Fatal(err)
	}
	if !Covers(set, filepath.Join(dl, "x.db")) {
		t.Error("a path through a dangling junction into the protected state is not covered")
	}
	// A junction above the protected paths is an ancestor of them.
	up := filepath.Join(root, "work", "up")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", up, filepath.Dir(state)).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %v %s", err, out)
	}
	if !CoversOrContains(set, up) {
		t.Error("a junction to the folder holding the protected paths is not an ancestor")
	}
}

func TestCanonical_ResolvesToDriveForm(t *testing.T) {
	_, cfg, _, _ := fixture(t)
	c, err := Canonical(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !PlainAbs(c) || c != strings.ToLower(c) {
		t.Errorf("Canonical(%q) = %q, want a lower-case drive path", cfg, c)
	}
	if got := stripDevicePrefix(`\\?\UNC\srv\share\x`); got != `\\srv\share\x` {
		t.Errorf("stripDevicePrefix UNC = %q", got)
	}
	if got := stripDevicePrefix(`\??\D:\x`); got != `D:\x` {
		t.Errorf("stripDevicePrefix NT = %q", got)
	}
	if got := stripDevicePrefix(`\\?\Volume{abc}\x`); got != `\\?\Volume{abc}\x` {
		t.Errorf("stripDevicePrefix volume = %q", got)
	}
}
