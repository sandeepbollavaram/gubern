package pathguard

// Fourth E3 core security review (2026-11-27): spellings not tried by rounds
// 1 to 3. A test that shows a real problem FAILS with "FINDING:"; a test
// that confirms a property passes.

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fold() is strings.ToLower, but NTFS compares names with its own upcase
// table. Any character the file system treats as equal to an ASCII letter
// while ToLower keeps it different would name a protected file that does
// not exist yet (gubern.cue.bak, a .new executable) without matching the
// protected text. Probe every BMP rune against real NTFS behaviour.
func TestE3R4_PathGuard_NTFSCaseFoldVersusToLower(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("NTFS only")
	}
	probe := t.TempDir()
	letters := "abcdefghijklmnopqrstuvwxyz"
	for _, c := range letters {
		if err := os.WriteFile(filepath.Join(probe, "p"+string(c)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	type hit struct {
		r      rune
		letter rune
	}
	var hits []hit
	for r := rune(0x80); r < 0xFFFF; r++ {
		if r >= 0xD800 && r <= 0xDFFF {
			continue
		}
		low := strings.ToLower(string(r))
		if len(low) == 1 && strings.Contains(letters, low) {
			continue // ToLower already folds it to the letter (fail closed)
		}
		st, err := os.Stat(filepath.Join(probe, "p"+string(r)))
		if err != nil {
			continue
		}
		for _, c := range letters {
			if st2, err := os.Stat(filepath.Join(probe, "p"+string(c))); err == nil && os.SameFile(st, st2) {
				hits = append(hits, hit{r, c})
			}
		}
	}
	// Now the guard itself, for each hit: a not-yet-existing protected
	// file spelled with the look-alike.
	dir := t.TempDir()
	prot := filepath.Join(dir, "gubern.cue.bak")
	set := CanonicalAll([]string{prot})
	var missed []string
	for _, h := range hits {
		name := strings.Replace("gubern.cue.bak", string(h.letter), string(h.r), 1)
		if name == "gubern.cue.bak" {
			continue
		}
		if !Covers(set, filepath.Join(dir, name)) {
			missed = append(missed, name)
		}
	}
	if len(missed) > 0 {
		t.Errorf("FINDING: NTFS treats these names as gubern.cue.bak but Covers doesn't: %q", missed)
	}
	t.Logf("NTFS-equal non-ASCII runes found: %d", len(hits))
}

// Confirm: other spellings of a protected directory and file are covered:
// mixed separators, a trailing dot or space per element, a drive-relative
// spelling, a very long path with "..", the 8.3 short name, forward-slash
// device prefixes, and \\?\UNC\ and \??\ forms.
func TestE3R4_PathGuard_OtherSpellings(t *testing.T) {
	dir := t.TempDir()
	long := filepath.Join(dir, "ProtectedStateFolderLongName")
	if err := os.MkdirAll(long, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(long, "gubern.cue")
	if err := os.WriteFile(cfg, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	set := CanonicalAll([]string{long})
	deep := long + strings.Repeat(`\aaaaaaaaaa\..`, 40) + `\gubern.cue`
	cands := []string{
		strings.ReplaceAll(cfg, `\`, "/"),
		strings.Replace(cfg, `\gubern.cue`, `/gubern.cue`, 1),
		cfg + ".",
		cfg + " ",
		cfg + ". .",
		strings.Replace(cfg, "ProtectedStateFolderLongName", "ProtectedStateFolderLongName. ", 1),
		strings.ToUpper(cfg),
		deep,
		`//?/` + cfg,
		`\??\` + cfg,
		`\\?\UNC\localhost\` + strings.Replace(cfg, ":", "$", 1),
		`\\localhost\` + strings.Replace(cfg, ":", "$", 1),
		`\\127.0.0.1\` + strings.Replace(cfg, ":", "$", 1),
		cfg + `::$DATA`,
		cfg + `:x`,
		long + `\NEW~1`,
	}
	if runtime.GOOS == "windows" {
		if short := shortName(long); short != "" && short != long {
			cands = append(cands, filepath.Join(short, "gubern.cue"))
		}
	}
	for _, c := range cands {
		if !Covers(set, c) {
			// A spelling the guard doesn't cover must at least not reach the
			// file.
			if st, err := os.Stat(c); err == nil {
				if st0, _ := os.Stat(cfg); os.SameFile(st, st0) {
					t.Errorf("FINDING: %q reaches the protected config and Covers says no", c)
				}
			}
		}
	}
}

func shortName(p string) string {
	return shortPath(p)
}
