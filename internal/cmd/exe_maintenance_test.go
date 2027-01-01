package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Executable maintenance with disposable fake binaries only.

type exeFixture struct {
	dir, exe, newBin, marker, fromSHA, toSHA string
}

func newExeFixture(t *testing.T) exeFixture {
	t.Helper()
	dir := t.TempDir()
	f := exeFixture{dir: dir, exe: filepath.Join(dir, "gubern.exe"), newBin: filepath.Join(dir, "download", "gubern-new.exe"), marker: filepath.Join(dir, "upgrade.json")}
	_ = os.MkdirAll(filepath.Dir(f.newBin), 0o700)
	_ = os.WriteFile(f.exe, []byte("old binary v1"), 0o755)
	_ = os.WriteFile(f.newBin, []byte("new binary v2"), 0o755)
	f.fromSHA, _ = fileSHA256(f.exe)
	f.toSHA, _ = fileSHA256(f.newBin)
	return f
}

func content(t *testing.T, p string) string {
	t.Helper()
	b, _ := os.ReadFile(p)
	return string(b)
}

// Normal upgrade: staged, swapped, confirmed by the self-check.
func TestExeUpgrade_Normal(t *testing.T) {
	f := newExeFixture(t)
	staged, err := stageUpgrade(f.newBin, filepath.Join(f.dir, "staging"), f.toSHA)
	if err != nil {
		t.Fatal(err)
	}
	if err := applyUpgrade(f.exe, staged, f.fromSHA, f.toSHA, f.marker); err != nil {
		t.Fatal(err)
	}
	if content(t, f.exe) != "new binary v2" {
		t.Fatal("not swapped")
	}
	out, err := recoverUpgrade(f.marker, func() error { return nil })
	if err != nil || out != "confirmed" {
		t.Fatalf("recover = %q %v", out, err)
	}
	if _, err := os.Stat(f.exe + ".old"); err == nil {
		t.Error("the old binary was kept after confirmation")
	}
	if out, _ := recoverUpgrade(f.marker, nil); out != "none" {
		t.Errorf("a second recover = %q", out)
	}
}

// A staged binary with the wrong hash is refused; a binary that changed
// after approval (either side) is refused before anything moves.
func TestExeUpgrade_HashBinding(t *testing.T) {
	f := newExeFixture(t)
	if _, err := stageUpgrade(f.newBin, filepath.Join(f.dir, "staging"), f.fromSHA); !errors.Is(err, errExeHash) {
		t.Fatalf("wrong staged hash: %v", err)
	}
	staged, _ := stageUpgrade(f.newBin, filepath.Join(f.dir, "staging"), f.toSHA)
	_ = os.WriteFile(staged, []byte("tampered after approval"), 0o755)
	if err := applyUpgrade(f.exe, staged, f.fromSHA, f.toSHA, f.marker); !errors.Is(err, errExeHash) {
		t.Fatalf("tampered staged binary: %v", err)
	}
	staged, _ = stageUpgrade(f.newBin, filepath.Join(f.dir, "staging"), f.toSHA)
	_ = os.WriteFile(f.exe, []byte("running binary replaced meanwhile"), 0o755)
	if err := applyUpgrade(f.exe, staged, f.fromSHA, f.toSHA, f.marker); !errors.Is(err, errExeHash) {
		t.Fatalf("running binary changed: %v", err)
	}
	if _, err := os.Stat(f.marker); err == nil {
		t.Fatal("a refused upgrade left a marker")
	}
}

// Interrupted mid-swap (the marker says swapping, the old binary is aside,
// a partial new one in place): the next start restores the old binary.
func TestExeUpgrade_InterruptedSwap(t *testing.T) {
	f := newExeFixture(t)
	_ = writeMarker(f.marker, upgradeMarker{State: "swapping", Exe: f.exe, From: f.fromSHA, To: f.toSHA})
	_ = os.Rename(f.exe, f.exe+".old")
	_ = os.WriteFile(f.exe, []byte("new bin"), 0o755) // partial copy
	out, err := recoverUpgrade(f.marker, nil)
	if out != "rolled-back" || err == nil {
		t.Fatalf("recover = %q %v", out, err)
	}
	if content(t, f.exe) != "old binary v1" {
		t.Fatalf("not restored: %q", content(t, f.exe))
	}
	if _, err := os.Stat(f.marker); err == nil {
		t.Fatal("marker kept after rollback")
	}
}

// The new binary fails its self-check: rolled back to the old one.
func TestExeUpgrade_FailedSelfCheckRollsBack(t *testing.T) {
	f := newExeFixture(t)
	staged, _ := stageUpgrade(f.newBin, filepath.Join(f.dir, "staging"), f.toSHA)
	if err := applyUpgrade(f.exe, staged, f.fromSHA, f.toSHA, f.marker); err != nil {
		t.Fatal(err)
	}
	out, err := recoverUpgrade(f.marker, func() error { return errors.New("audit chain doesn't verify") })
	if out != "rolled-back" || err == nil || content(t, f.exe) != "old binary v1" {
		t.Fatalf("recover = %q %v, exe %q", out, err, content(t, f.exe))
	}
}
