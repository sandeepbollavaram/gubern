package breakglass

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// An external anchor must sit outside the journal's folder; with one there,
// replacing the journal folder's files (journal and head) is detected.
func TestExternalFileAnchor(t *testing.T) {
	root := t.TempDir()
	jpath := filepath.Join(root, "data", "emergency.journal")
	_ = os.MkdirAll(filepath.Dir(jpath), 0o700)
	for _, inside := range []string{filepath.Join(root, "data", "x.head"), filepath.Join(root, "data", "sub", "x.head"), filepath.Join(root, "DATA", "x.head")} {
		if _, err := NewExternalFileAnchor(jpath, inside, testKey); !errors.Is(err, ErrAnchorPlacement) && !(filepath.Separator == '/' && inside == filepath.Join(root, "DATA", "x.head")) {
			t.Errorf("anchor %s accepted: %v", inside, err)
		}
	}
	apath := filepath.Join(root, "config", "emergency.anchor")
	_ = os.MkdirAll(filepath.Dir(apath), 0o700)
	anchor, err := NewExternalFileAnchor(jpath, apath, testKey)
	if err != nil {
		t.Fatal(err)
	}
	j, err := OpenJournalAnchored(jpath, testKey, anchor)
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(j, nil)
	c := &clock{t: time.Date(2026, 11, 15, 1, 0, 0, 0, time.UTC)}
	m.now = c.now
	if _, err := m.Start(owner(c)); err != nil {
		t.Fatal(err)
	}
	_ = j.Close()
	// The journal's whole folder is rolled back to empty.
	if err := os.RemoveAll(filepath.Dir(jpath)); err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Dir(jpath), 0o700)
	if _, err := OpenJournalAnchored(jpath, testKey, anchor); !errors.Is(err, ErrJournalBroken) {
		t.Fatalf("journal folder rolled back, external anchor kept: %v", err)
	}
	if _, err := NewExternalFileAnchor(jpath, apath, []byte("short")); err == nil {
		t.Fatal("short anchor key accepted")
	}
}
