package pathguard

// Tests for the second E3 review fixes: WriteFile (R2-10) and ReadGuard
// (R2-2).

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteFile_WritesOrdinaryFilesAndRefusesProtected(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, "state")
	if err := os.MkdirAll(state, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(root, "gubern.cue")
	if err := os.WriteFile(cfg, []byte("ORIGINAL"), 0o644); err != nil {
		t.Fatal(err)
	}
	set := CanonicalAll([]string{cfg, state})

	ok := filepath.Join(root, "ok.txt")
	if err := WriteFile(set, ok, []byte("a long first version")); err != nil {
		t.Fatal(err)
	}
	if err := WriteFile(set, ok, []byte("short")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(ok); string(b) != "short" {
		t.Errorf("overwrite = %q, want truncated %q", b, "short")
	}
	for _, p := range []string{cfg, filepath.Join(state, "new.db")} {
		if err := WriteFile(set, p, []byte("X")); !errors.Is(err, ErrProtected) {
			t.Errorf("WriteFile(%s) = %v, want ErrProtected", p, err)
		}
	}
	if b, _ := os.ReadFile(cfg); string(b) != "ORIGINAL" {
		t.Errorf("protected config changed: %q", b)
	}
	if _, err := os.Stat(filepath.Join(state, "new.db")); err == nil {
		t.Error("a file was left in the protected dir")
	}
}

// handleCovered is the check WriteFile makes after the open; a file opened
// inside a protected dir is caught by it, and one it created there is
// removed again.
func TestWriteFile_HandleCheckRemovesCreatedFile(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, "state")
	if err := os.MkdirAll(state, 0o755); err != nil {
		t.Fatal(err)
	}
	set := CanonicalAll([]string{state})
	p := filepath.Join(state, "planted.db")
	f, created, err := openNoTruncate(p)
	if err != nil {
		t.Fatal(err)
	}
	final, err := handlePath(f)
	if err != nil {
		t.Fatal(err)
	}
	if !created || !handleCovered(set, final, f) {
		t.Fatalf("created=%v covered=%v for %s", created, handleCovered(set, final, f), final)
	}
	removeCreated(f, final)
	_ = f.Close()
	if _, err := os.Stat(p); err == nil {
		t.Error("the created file is still there")
	}
}

func TestReadGuard_DeniesStateAllowsConfigAndWorkspace(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(filepath.Join(home, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(home, "master.key")
	cfgInHome := filepath.Join(home, "gubern.cue")
	ws := filepath.Join(root, "ws.txt")
	for _, p := range []string{key, cfgInHome, ws} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	g := NewReadGuard(CanonicalAll([]string{home, cfgInHome}))
	for p, want := range map[string]bool{
		key: true, home: true, filepath.Join(home, "state", "x.db"): true,
		cfgInHome: false, ws: false, root: false,
	} {
		if got := g.Denied(p); got != want {
			t.Errorf("Denied(%s) = %v, want %v", p, got, want)
		}
	}
	if !g.Overlaps(root) || g.Overlaps(ws) {
		t.Error("Overlaps: root holds home; ws.txt doesn't")
	}
	// A hard link to the key, outside the protected dir.
	hl := filepath.Join(root, "innocent.txt")
	if err := os.Link(key, hl); err == nil && !g.Denied(hl) {
		t.Error("a hard link to the master key is readable")
	}
}

func TestReadGuard_ReadFile(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, "state")
	if err := os.MkdirAll(state, 0o755); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(state, "master.key")
	ok := filepath.Join(root, "ok.txt")
	_ = os.WriteFile(key, []byte("K"), 0o600)
	_ = os.WriteFile(ok, []byte("fine"), 0o600)
	g := NewReadGuard(CanonicalAll([]string{state}))
	if b, err := g.ReadFile(ok); err != nil || string(b) != "fine" {
		t.Errorf("ReadFile(ok) = %q, %v", b, err)
	}
	if _, err := g.ReadFile(key); !errors.Is(err, ErrProtected) {
		t.Errorf("ReadFile(key) = %v, want ErrProtected", err)
	}
	f, err := os.Open(key)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	final, err := handlePath(f)
	if err != nil {
		t.Fatal(err)
	}
	if !g.deniedHandle(final, f) {
		t.Errorf("deniedHandle(%s) = false", final)
	}
}
