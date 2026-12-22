package pathguard

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// fixture lays out a protected config file and state directory next to an
// unprotected work folder, and returns the canonical protected set.
func fixture(t *testing.T) (root, cfg, state string, set []string) {
	t.Helper()
	root = t.TempDir()
	cfg = filepath.Join(root, "home", "gubern.cue")
	state = filepath.Join(root, "home", "state")
	for _, d := range []string{state, filepath.Join(root, "work"), filepath.Join(root, "home", "state2")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(cfg, []byte("cfg"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "identity.db"), []byte("id"), 0o600); err != nil {
		t.Fatal(err)
	}
	return root, cfg, state, CanonicalAll([]string{cfg, state, ""})
}

func TestCovers_PlainNames(t *testing.T) {
	root, cfg, state, set := fixture(t)
	if len(set) != 2 {
		t.Fatalf("CanonicalAll kept %d entries, want 2 (blank dropped)", len(set))
	}
	for _, p := range []string{
		cfg,
		state,
		filepath.Join(state, "identity.db"),
		filepath.Join(state, "not-yet", "new.db"), // a path about to be created
		filepath.Join(root, "home", "state", "..", "gubern.cue"),
		filepath.ToSlash(cfg),
	} {
		if !Covers(set, p) {
			t.Errorf("Covers(%q) = false, want true", p)
		}
	}
	for _, p := range []string{
		filepath.Join(root, "work", "a.txt"),
		filepath.Join(root, "home", "state2", "x"), // a sibling sharing the prefix
		filepath.Join(root, "home"),                // an ancestor is not inside
		cfg + ".bak",
	} {
		if Covers(set, p) {
			t.Errorf("Covers(%q) = true, want false", p)
		}
	}
	if Covers(nil, cfg) || Covers(set, "") || Covers(set, "  ") {
		t.Error("an empty set or an empty path is covered")
	}
}

// E3 review F3: a folder that holds a protected path.
func TestCoversOrContains_Ancestors(t *testing.T) {
	root, _, _, set := fixture(t)
	for _, p := range []string{filepath.Join(root, "home"), root} {
		if Covers(set, p) {
			t.Errorf("Covers(%q) = true; only CoversOrContains should hold an ancestor", p)
		}
		if !CoversOrContains(set, p) {
			t.Errorf("CoversOrContains(%q) = false, want true", p)
		}
	}
	for _, p := range []string{filepath.Join(root, "work"), filepath.Join(root, "home", "state2")} {
		if CoversOrContains(set, p) {
			t.Errorf("CoversOrContains(%q) = true, want false", p)
		}
	}
}

// E3 review F10: a hard link is a second name for the same file, inside a
// protected directory or for a protected file.
func TestCovers_HardLinks(t *testing.T) {
	root, cfg, state, set := fixture(t)
	toCfg := filepath.Join(root, "work", "notes.txt")
	if err := os.Link(cfg, toCfg); err != nil {
		t.Skipf("hard link: %v", err)
	}
	toState := filepath.Join(root, "work", "copy.db")
	if err := os.Link(filepath.Join(state, "identity.db"), toState); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{toCfg, toState} {
		if !Covers(set, p) {
			t.Errorf("Covers(hard link %q) = false, want true", p)
		}
		if TextCovers(set, p) {
			t.Errorf("TextCovers(%q) = true; it is the name-only check", p)
		}
	}
	// An ordinary file with one name is not walked for.
	plain := filepath.Join(root, "work", "plain.txt")
	if err := os.WriteFile(plain, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if Covers(set, plain) {
		t.Error("a plain unlinked file is covered")
	}
}

func TestCovers_SymlinkIntoProtected(t *testing.T) {
	root, _, state, set := fixture(t)
	link := filepath.Join(root, "work", "link")
	if err := os.Symlink(state, link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	if !Covers(set, filepath.Join(link, "identity.db")) || !Covers(set, filepath.Join(link, "new.db")) {
		t.Error("a symlink into the protected state is not covered")
	}
	// A dangling link whose stored target lies in the protected state: a
	// write through it would create the target.
	dangling := filepath.Join(root, "work", "dangling")
	if err := os.Symlink(filepath.Join(state, "missing.db"), dangling); err != nil {
		t.Fatal(err)
	}
	if !Covers(set, dangling) {
		t.Error("a dangling symlink into the protected state is not covered")
	}
}

func TestCanonical_RefusesNUL(t *testing.T) {
	if _, err := Canonical("a\x00b"); !errors.Is(err, ErrSpelling) {
		t.Fatalf("Canonical with NUL: %v, want ErrSpelling", err)
	}
	if !Covers([]string{"x"}, "a\x00b") {
		t.Error("an uncanonicalisable path must be covered (fail closed)")
	}
}
