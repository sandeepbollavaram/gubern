package pcfiles

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Decision D18: Gubern's active config and executable can be read through PC
// file access but never written, renamed, moved or deleted.
func TestWriteProtected_ReadableNeverChangeable(t *testing.T) {
	f := newFixture(t, Write)
	cfg := filepath.Join(f.root, "work", "gubern.cue")
	exe := filepath.Join(f.root, "bin", "gubern.exe")
	for _, p := range []string{cfg, exe} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("original"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f.a.SetWriteProtected([]string{cfg, exe})

	// Reading still works.
	fh, _, err := f.a.OpenFile(cfg)
	if err != nil {
		t.Fatalf("read of the config refused: %v", err)
	}
	_ = fh.Close()

	other := filepath.Join(f.root, "work", "other.cue")
	checks := map[string]error{}
	_, _, checks["write"] = f.a.WriteFile(cfg, strings.NewReader("evil"), true)
	_, checks["delete"] = f.a.Delete(exe)
	_, _, checks["rename away"] = f.a.Rename(cfg, other)
	_ = os.WriteFile(other, []byte("decoy"), 0o644)
	_, checks["delete decoy first"] = f.a.Delete(other) // not protected: allowed
	_, _, checks["rename onto"] = f.a.Rename(filepath.Join(f.root, "work"), filepath.Join(f.root, "bin", "gubern.exe"))
	for name, err := range checks {
		if name == "delete decoy first" {
			if err != nil {
				t.Errorf("%s: %v (ordinary files stay changeable)", name, err)
			}
			continue
		}
		if !errors.Is(err, ErrProtected) {
			t.Errorf("%s: err = %v, want ErrProtected", name, err)
		}
	}
	for _, p := range []string{cfg, exe} {
		if b, _ := os.ReadFile(p); string(b) != "original" {
			t.Errorf("%s changed: %q", p, b)
		}
	}
}

// A link to a protected file is followed before the check.
func TestWriteProtected_LinkIsResolved(t *testing.T) {
	f := newFixture(t, Write)
	cfg := filepath.Join(f.root, "gubern.cue")
	_ = os.WriteFile(cfg, []byte("original"), 0o644)
	f.a.SetWriteProtected([]string{cfg})
	link := filepath.Join(f.root, "alias.cue")
	if err := os.Symlink(cfg, link); err != nil {
		t.Skipf("can't create a symlink here: %v", err)
	}
	if _, _, err := f.a.WriteFile(link, strings.NewReader("evil"), true); !errors.Is(err, ErrProtected) {
		t.Errorf("write through a link: err = %v, want ErrProtected", err)
	}
	if b, _ := os.ReadFile(cfg); string(b) != "original" {
		t.Errorf("config changed through a link: %q", b)
	}
}
