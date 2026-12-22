package nodes

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// E10 scoped re-review: the ledger lock.

func TestE10R2_LedgerAllowsOneOpenerAtATime(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ledger")
	a, err := OpenLedger(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Claim("g1"); err != nil {
		t.Fatal(err)
	}
	// The same file named another way.
	spellings := []string{
		path,
		filepath.Join(dir, ".", "ledger"),
		filepath.Join(dir, "sub", "..", "ledger"),
	}
	if runtime.GOOS == "windows" {
		spellings = append(spellings, strings.ToUpper(path), `\\?\`+path)
	}
	for _, sp := range spellings {
		if sp != path {
			_ = os.MkdirAll(filepath.Join(dir, "sub"), 0o700)
		}
		if b, err := OpenLedger(sp); err == nil {
			_ = b.Close()
			t.Errorf("FINDING: a second opener got the ledger through %q while the first held it", sp)
		}
	}
	// Failed openers must not release or damage the first one's hold.
	if err := a.Claim("g1"); !errors.Is(err, ErrReplay) {
		t.Fatalf("after failed openers, a repeat claim: %v", err)
	}
	if b, err := OpenLedger(path); err == nil {
		_ = b.Close()
		t.Fatal("FINDING: a failed opener released the lock")
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := OpenLedger(path)
	if err != nil {
		t.Fatalf("after Close the ledger can't be opened: %v", err)
	}
	defer func() { _ = b.Close() }()
	if err := b.Claim("g1"); !errors.Is(err, ErrReplay) {
		t.Fatalf("FINDING: a grant claimed before the close ran again after reopening: %v", err)
	}
}
