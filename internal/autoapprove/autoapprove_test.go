package autoapprove

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSwitch_OffByDefault(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "auto-approve.json"))
	if err != nil {
		t.Fatal(err)
	}
	if on, who := s.Enabled(); on || who != "" {
		t.Fatalf("a new switch is on (%v, %q); it must start off", on, who)
	}
}

func TestSwitch_PersistsAcrossRestarts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auto-approve.json")
	s, _ := Open(path)
	var seen []bool
	s.Watch(func(p Policy) { seen = append(seen, p.Enabled) })
	if _, err := s.Set(true, "owner", "dashboard"); err != nil {
		t.Fatal(err)
	}
	s.Count()
	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	p := again.Get()
	if !p.Enabled || p.PrincipalID != "owner" || p.ChangedVia != "dashboard" || p.Decided != 1 || p.Since.IsZero() {
		t.Fatalf("after a restart: %+v", p)
	}
	if _, err := again.Set(false, "phone-owner", "mobile"); err != nil {
		t.Fatal(err)
	}
	if on, who := again.Enabled(); on || who != "" {
		t.Fatalf("turned off, still (%v, %q)", on, who)
	}
	if len(seen) != 1 || !seen[0] {
		t.Fatalf("watcher saw %v", seen)
	}
}

func TestSwitch_OnNeedsAnOwner(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "a.json"))
	if _, err := s.Set(true, "", "api"); err == nil {
		t.Fatal("turning it on without a principal must fail")
	}
}

// A corrupt or hand-edited file is an error, never a silent on or off.
func TestSwitch_CorruptFileIsAnError(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.json")
	_ = os.WriteFile(bad, []byte("{not json"), 0o600)
	if _, err := Open(bad); err == nil {
		t.Fatal("corrupt file accepted")
	}
	ownerless := filepath.Join(dir, "ownerless.json")
	_ = os.WriteFile(ownerless, []byte(`{"enabled":true}`), 0o600)
	if _, err := Open(ownerless); err == nil {
		t.Fatal("on without an owner accepted")
	}
}
