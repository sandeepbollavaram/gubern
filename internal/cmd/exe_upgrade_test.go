package cmd

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/update"
)

// Governed executable upgrades with disposable FAKE binaries only: nothing
// here touches the real executable, a real key, or the network.

// fakePE is a minimal PE header for machine m, padded, tagged with body.
func fakePE(machine uint16, body string) []byte {
	b := make([]byte, 0x200)
	copy(b, "MZ")
	binary.LittleEndian.PutUint32(b[0x3C:], 0x80)
	copy(b[0x80:], "PE\x00\x00")
	binary.LittleEndian.PutUint16(b[0x84:], machine)
	return append(b, body...)
}

type upgradeFx struct {
	m        exeMaintenance
	svc      *approvals.Service
	dir      string
	pub      string
	priv     ed25519.PrivateKey
	audits   []string
	auditErr map[string]error
	restarts int
}

func newUpgradeFx(t *testing.T) *upgradeFx {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	f := &upgradeFx{dir: t.TempDir(), pub: base64.StdEncoding.EncodeToString(pub), priv: priv, auditErr: map[string]error{}}
	exe := filepath.Join(f.dir, "install", "gubern.exe")
	_ = os.MkdirAll(filepath.Dir(exe), 0o700)
	_ = os.WriteFile(exe, fakePE(0x8664, "old binary v1.0.0"), 0o755)
	f.svc = pushService(t)
	var mu sync.Mutex
	f.m = exeMaintenance{
		exe: exe, version: "v1.0.0",
		stagingDir: filepath.Join(f.dir, "staging"), marker: filepath.Join(f.dir, "upgrade.json"),
		pubKey: f.pub, goos: "windows", goarch: "amd64", minSize: 64,
		approvals: f.svc, logger: quietLog(), mu: &sync.Mutex{},
		audit: func(action, _ string, _ map[string]any) error {
			mu.Lock()
			defer mu.Unlock()
			f.audits = append(f.audits, action)
			return f.auditErr[action]
		},
		restart: func(string) error { f.restarts++; return nil },
	}
	return f
}

// bundle writes a release bundle; sign signs checksums with key (nil: the
// fixture's key).
func (f *upgradeFx) bundle(t *testing.T, name, version string, bin []byte, sign ed25519.PrivateKey) string {
	t.Helper()
	dir := filepath.Join(f.dir, "incoming", name)
	_ = os.MkdirAll(dir, 0o700)
	_ = os.WriteFile(filepath.Join(dir, "version.txt"), []byte(version+"\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "gubern.exe"), bin, 0o755)
	sha, _ := fileSHA256(filepath.Join(dir, "gubern.exe"))
	sums := []byte(sha + "  gubern.exe\n")
	_ = os.WriteFile(filepath.Join(dir, "checksums.txt"), sums, 0o600)
	if sign == nil {
		sign = f.priv
	}
	_ = os.WriteFile(filepath.Join(dir, "checksums.txt.sig"), []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(sign, sums))), 0o600)
	return dir
}

func (f *upgradeFx) has(action string) bool {
	for _, a := range f.audits {
		if a == action {
			return true
		}
	}
	return false
}

func TestExeUpgrade_GovernedLifecycle(t *testing.T) {
	f := newUpgradeFx(t)
	ctx := context.Background()
	newBin := fakePE(0x8664, "new binary v1.1.0")
	dir := f.bundle(t, "v1.1.0", "v1.1.0", newBin, nil)
	id, plan, err := f.m.ProposeUpgrade(ctx, dir, "monthly security update", "s", "owner")
	if err != nil {
		t.Fatal(err)
	}
	a, _ := f.svc.Get(id)
	if !a.HumanRequired || a.Tool != "exe_upgrade" || a.Risk != "HIGH RISK" || plan.ToVersion != "v1.1.0" || plan.FromVersion != "v1.0.0" {
		t.Fatalf("approval = %+v plan = %+v", a, plan)
	}
	if content(t, f.m.exe) != string(fakePE(0x8664, "old binary v1.0.0")) {
		t.Fatal("replaced before approval")
	}
	// Not yet approved; and auto-approve can't approve it.
	if err := f.m.ApplyApproved(ctx, id, plan); err == nil {
		t.Fatal("applied without approval")
	}
	if _, err := f.svc.Decide(ctx, id, approvals.Decision{Approve: true, Decider: approvals.Decider{PrincipalID: "owner", Channel: approvals.AutomaticChannel}}); err == nil {
		t.Fatal("auto-approve decided an executable upgrade")
	}
	approve(t, f.svc, a)
	// An approval for this upgrade doesn't cover a different plan.
	other := plan
	other.ToSHA = "0000000000000000000000000000000000000000000000000000000000000000"
	if err := f.m.ApplyApproved(ctx, id, other); err == nil {
		t.Fatal("approval applied to another plan")
	}
	if err := f.m.ApplyApproved(ctx, id, plan); err != nil {
		t.Fatal(err)
	}
	if content(t, f.m.exe) != string(newBin) || f.restarts != 1 {
		t.Fatalf("not swapped/restarted: restarts=%d", f.restarts)
	}
	if _, err := os.Stat(f.m.exe + ".old"); err != nil {
		t.Fatal("no rollback copy kept before the self-check")
	}
	if err := f.m.ApplyApproved(ctx, id, plan); err == nil {
		t.Fatal("an approval was used twice")
	}
	out, err := f.m.RecoverAtStart(func() error { return nil })
	if err != nil || out != "confirmed" {
		t.Fatalf("recover = %q %v", out, err)
	}
	for _, want := range []string{"maintenance.exe.upgrade_proposed", "maintenance.exe.upgrade_applying", "maintenance.exe.swapped", "maintenance.exe.upgrade_confirmed"} {
		if !f.has(want) {
			t.Errorf("not audited: %s (%v)", want, f.audits)
		}
	}
}

func TestExeUpgrade_NoPinnedKeyRefuses(t *testing.T) {
	f := newUpgradeFx(t)
	f.m.pubKey = ""
	dir := f.bundle(t, "v1.1.0", "v1.1.0", fakePE(0x8664, "new"), nil)
	if _, _, err := f.m.ProposeUpgrade(context.Background(), dir, "monthly security update", "s", "owner"); !errors.Is(err, update.ErrNoPinnedKey) {
		t.Fatalf("upgrade without a pinned key: %v", err)
	}
	if _, err := os.Stat(f.m.stagingDir); err == nil {
		t.Fatal("something was staged")
	}
}

func TestExeUpgrade_CandidateRefusals(t *testing.T) {
	_, otherKey, _ := ed25519.GenerateKey(rand.Reader)
	cases := map[string]func(f *upgradeFx) string{
		"signed by another key": func(f *upgradeFx) string { return f.bundle(t, "a", "v1.1.0", fakePE(0x8664, "x"), otherKey) },
		"binary changed after signing": func(f *upgradeFx) string {
			d := f.bundle(t, "b", "v1.1.0", fakePE(0x8664, "x"), nil)
			_ = os.WriteFile(filepath.Join(d, "gubern.exe"), fakePE(0x8664, "tampered"), 0o755)
			return d
		},
		"no signature": func(f *upgradeFx) string {
			d := f.bundle(t, "c", "v1.1.0", fakePE(0x8664, "x"), nil)
			_ = os.Remove(filepath.Join(d, "checksums.txt.sig"))
			return d
		},
		"another CPU (arm64)": func(f *upgradeFx) string { return f.bundle(t, "d", "v1.1.0", fakePE(0xAA64, "x"), nil) },
		"a Linux binary": func(f *upgradeFx) string {
			return f.bundle(t, "e", "v1.1.0", append([]byte("\x7fELF\x02\x01\x01"), make([]byte, 200)...), nil)
		},
		"a script": func(f *upgradeFx) string {
			return f.bundle(t, "f", "v1.1.0", []byte("#!/bin/sh\nrm -rf /\n"+string(make([]byte, 100))), nil)
		},
		"too small":             func(f *upgradeFx) string { return f.bundle(t, "g", "v1.1.0", []byte("MZ"), nil) },
		"not a release version": func(f *upgradeFx) string { return f.bundle(t, "h", "latest; rm -rf", fakePE(0x8664, "x"), nil) },
		"checksums omit the exe": func(f *upgradeFx) string {
			d := f.bundle(t, "i", "v1.1.0", fakePE(0x8664, "x"), nil)
			sums := []byte("0000  other.exe\n")
			_ = os.WriteFile(filepath.Join(d, "checksums.txt"), sums, 0o600)
			_ = os.WriteFile(filepath.Join(d, "checksums.txt.sig"), []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(f.priv, sums))), 0o600)
			return d
		},
	}
	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			f := newUpgradeFx(t)
			dir := mk(f)
			if _, _, err := f.m.ProposeUpgrade(context.Background(), dir, "monthly security update", "s", "owner"); !errors.Is(err, errUpgradeCandidate) {
				t.Fatalf("accepted or wrong error: %v", err)
			}
			if !f.has("maintenance.exe.upgrade_refused") {
				t.Fatal("refusal not audited")
			}
			if list, _ := f.svc.List(approvals.Filter{SessionID: "s"}); len(list) != 0 {
				t.Fatal("an approval was opened for a refused candidate")
			}
		})
	}
	// The same binary as the running one.
	f := newUpgradeFx(t)
	dir := f.bundle(t, "same", "v1.0.0", fakePE(0x8664, "old binary v1.0.0"), nil)
	if _, _, err := f.m.ProposeUpgrade(context.Background(), dir, "monthly security update", "s", "owner"); !errors.Is(err, errUpgradeSame) {
		t.Fatalf("same binary: %v", err)
	}
}

// Changed after approval, audit down, failed self-check: never installed,
// or rolled back to the approved old binary.
func TestExeUpgrade_FailClosedAndRollback(t *testing.T) {
	ctx := context.Background()
	old := string(fakePE(0x8664, "old binary v1.0.0"))
	setup := func(t *testing.T) (*upgradeFx, string, exePlan) {
		f := newUpgradeFx(t)
		id, plan, err := f.m.ProposeUpgrade(ctx, f.bundle(t, "n", "v1.1.0", fakePE(0x8664, "new"), nil), "monthly security update", "s", "owner")
		if err != nil {
			t.Fatal(err)
		}
		a, _ := f.svc.Get(id)
		approve(t, f.svc, a)
		return f, id, plan
	}
	t.Run("running binary replaced after approval", func(t *testing.T) {
		f, id, plan := setup(t)
		_ = os.WriteFile(f.m.exe, fakePE(0x8664, "someone else's binary"), 0o755)
		if err := f.m.ApplyApproved(ctx, id, plan); !errors.Is(err, errExeHash) {
			t.Fatalf("applied over a changed binary: %v", err)
		}
		if _, err := os.Stat(f.m.marker); err == nil {
			t.Fatal("marker left behind")
		}
	})
	t.Run("staged binary tampered after approval", func(t *testing.T) {
		f, id, plan := setup(t)
		_ = os.WriteFile(plan.Staged, fakePE(0x8664, "evil"), 0o755)
		if err := f.m.ApplyApproved(ctx, id, plan); !errors.Is(err, errExeHash) || content(t, f.m.exe) != old {
			t.Fatalf("installed a tampered staged binary: %v", err)
		}
	})
	t.Run("audit can't record the upgrade", func(t *testing.T) {
		f, id, plan := setup(t)
		f.auditErr["maintenance.exe.upgrade_applying"] = errors.New("disk full")
		if err := f.m.ApplyApproved(ctx, id, plan); err == nil || content(t, f.m.exe) != old || f.restarts != 0 {
			t.Fatalf("upgraded without an audit record: %v", err)
		}
	})
	t.Run("self-check fails: rolled back", func(t *testing.T) {
		f, id, plan := setup(t)
		if err := f.m.ApplyApproved(ctx, id, plan); err != nil {
			t.Fatal(err)
		}
		out, err := f.m.RecoverAtStart(func() error { return errors.New("audit chain doesn't verify") })
		if out != "rolled-back" || err == nil || content(t, f.m.exe) != old || !f.has("maintenance.exe.upgrade_rolled_back") {
			t.Fatalf("recover = %q %v audits=%v", out, err, f.audits)
		}
	})
	t.Run("crash mid-swap: rolled back at start", func(t *testing.T) {
		f, _, plan := setup(t)
		_ = writeMarker(f.m.marker, upgradeMarker{State: "swapping", Exe: f.m.exe, From: plan.FromSHA, To: plan.ToSHA})
		_ = os.Rename(f.m.exe, f.m.exe+".old")
		_ = os.WriteFile(f.m.exe, []byte("MZ partial"), 0o755)
		out, err := f.m.RecoverAtStart(nil)
		if out != "rolled-back" || err == nil || content(t, f.m.exe) != old {
			t.Fatalf("recover = %q %v", out, err)
		}
	})
}
