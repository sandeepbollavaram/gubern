package cmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/api"
	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/audit"
	agentskills "github.com/sandeepbollavaram/vortex/internal/skills"
)

func writeSkill(t *testing.T, ws, name, body string) {
	t.Helper()
	dir := filepath.Join(ws, ".agents", "skills", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	doc := "---\nname: " + name + "\ndescription: Does " + name + "\nallowed-tools: run_terminal\n---\n" + body
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSkillsBackend_RealFiles(t *testing.T) {
	ws := t.TempDir()
	cfg := t.TempDir()
	writeSkill(t, ws, "dev-checks", "Run the tests.")
	writeSkill(t, ws, "release-check", "Check the release notes.")
	b := newSkillsBackend(ws, cfg, nil, nil, nil)

	list, problems, err := b.List()
	if err != nil || len(problems) != 0 || len(list) != 2 {
		t.Fatalf("List = %v %v %v", list, problems, err)
	}
	if list[0].Path != ".agents/skills/dev-checks/SKILL.md" || !list[0].Enabled || len(list[0].AllowedTools) != 1 {
		t.Errorf("info = %+v", list[0])
	}

	info, body, err := b.Get("release-check")
	if err != nil || body != "Check the release notes." || info.Hash == "" {
		t.Fatalf("Get = %+v %q %v", info, body, err)
	}
	if _, _, err := b.Get("missing"); !errors.Is(err, api.ErrSkillNotFound) {
		t.Errorf("Get missing = %v", err)
	}

	if err := b.SetEnabled("dev-checks", false); err != nil {
		t.Fatal(err)
	}
	list, _, _ = b.List()
	if list[0].Name != "dev-checks" || list[0].Enabled {
		t.Errorf("after disable: %+v", list[0])
	}
}

func openTestApprovals(t *testing.T) *approvals.Service {
	t.Helper()
	svc, _, err := approvals.Open(filepath.Join(t.TempDir(), "approvals.db"), approvals.Options{
		TTL: time.Minute,
		Authorizer: func(_ context.Context, _ approvals.Approval, d approvals.Decider) (approvals.Decider, error) {
			return d, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	return svc
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if ok() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// TestSkillsBackend_InstallOnlyAfterApproval: an install opens a HIGH-risk
// approval showing the files and tree hash; nothing lands in the workspace
// until it is approved, and then the skill is pinned in the lock.
func TestSkillsBackend_InstallOnlyAfterApproval(t *testing.T) {
	ws, cfg := t.TempDir(), t.TempDir()
	src := filepath.Join(t.TempDir(), "lint-fix")
	writeSkill(t, filepath.Dir(src), "lint-fix", "Fix lint.")
	// writeSkill nests under .agents/skills; point at that folder.
	src = filepath.Join(filepath.Dir(src), ".agents", "skills", "lint-fix")
	svc := openTestApprovals(t)
	b := newSkillsBackend(ws, cfg, svc, nil, nil)

	res, err := b.PrepareInstall(context.Background(), src, "skill-install-t1", "p-owner")
	if err != nil {
		t.Fatal(err)
	}
	a, err := svc.Get(res.ApprovalID)
	if err != nil || a.Risk != "HIGH RISK" || a.Tool != "skill_install" || !strings.Contains(a.Preview, res.TreeHash) {
		t.Fatalf("approval = %+v, %v", a, err)
	}
	target := filepath.Join(ws, ".agents", "skills", "lint-fix")
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatal("skill installed before approval")
	}
	if _, err := svc.Decide(context.Background(), a.ID, approvals.Decision{Approve: true, ActionHash: a.ActionHash, Decider: approvals.Decider{PrincipalID: "p-owner", Channel: "mobile"}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the install", func() bool { _, err := os.Stat(filepath.Join(target, "SKILL.md")); return err == nil })
	var got api.SkillInfo
	waitFor(t, "the lock", func() bool {
		list, _, _ := b.List()
		for _, s := range list {
			if s.Name == "lint-fix" {
				got = s
			}
		}
		return got.Pinned
	})
	if !got.Enabled || got.Tampered || got.Source != src {
		t.Errorf("installed skill = %+v", got)
	}
}

func TestSkillsBackend_RejectedInstallLeavesNothing(t *testing.T) {
	ws, cfg := t.TempDir(), t.TempDir()
	srcRoot := t.TempDir()
	writeSkill(t, srcRoot, "notes", "Take notes.")
	src := filepath.Join(srcRoot, ".agents", "skills", "notes")
	svc := openTestApprovals(t)
	b := newSkillsBackend(ws, cfg, svc, nil, nil)
	res, err := b.PrepareInstall(context.Background(), src, "skill-install-t2", "p-owner")
	if err != nil {
		t.Fatal(err)
	}
	a, _ := svc.Get(res.ApprovalID)
	if _, err := svc.Decide(context.Background(), a.ID, approvals.Decision{Approve: false, ActionHash: a.ActionHash, Decider: approvals.Decider{PrincipalID: "p-owner", Channel: "api"}}); err != nil {
		t.Fatal(err)
	}
	q := agentskills.QuarantineDir(cfg)
	waitFor(t, "quarantine cleanup", func() bool { e, _ := os.ReadDir(q); return len(e) == 0 })
	if _, err := os.Stat(filepath.Join(ws, ".agents", "skills", "notes")); !os.IsNotExist(err) {
		t.Error("rejected skill was installed")
	}
	if _, err := b.PrepareInstall(context.Background(), "https://example.com/x.git@main", "skill-install-t3", "p"); !errors.Is(err, api.ErrInstallInput) {
		t.Errorf("unpinned git source = %v, want ErrInstallInput", err)
	}
}

func TestSkillsBackend_Sidecar(t *testing.T) {
	ws := t.TempDir()
	writeSkill(t, ws, "notes", "Take notes.")
	dir := filepath.Join(ws, ".agents", "skills", "notes", "agents")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "gubern.yaml"), []byte("display_name: Meeting notes\nevals: evals.json\ntags: docs\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	list, _, err := newSkillsBackend(ws, t.TempDir(), nil, nil, nil).List()
	if err != nil || len(list) != 1 {
		t.Fatal(list, err)
	}
	if s := list[0]; s.DisplayName != "Meeting notes" || s.Evals != "evals.json" || len(s.Tags) != 1 || s.SidecarError != "" {
		t.Errorf("info = %+v", s)
	}
}

// An approved install doesn't run while the audit log can't be written
// (decision D19, ninth E3 review R9-2): the intent is written first, and
// when it can't be, nothing lands in the workspace and the quarantine copy
// is discarded. With the audit log up, the intent precedes the outcome and
// the approval is used once.
func TestSkillsBackend_InstallRefusedWithAuditDown(t *testing.T) {
	ws, cfg := t.TempDir(), t.TempDir()
	srcRoot := t.TempDir()
	writeSkill(t, srcRoot, "notes", "Take notes.")
	src := filepath.Join(srcRoot, ".agents", "skills", "notes")
	svc := openTestApprovals(t)
	b := newSkillsBackend(ws, cfg, svc, e3r9BrokenAudit(t), nil)
	res, err := b.PrepareInstall(context.Background(), src, "skill-install-d19", "p-owner")
	if err != nil {
		t.Fatal(err)
	}
	a, _ := svc.Get(res.ApprovalID)
	if _, err := svc.Decide(context.Background(), a.ID, approvals.Decision{Approve: true, ActionHash: a.ActionHash, Decider: approvals.Decider{PrincipalID: "p-owner", Channel: "dashboard"}}); err != nil {
		t.Fatal(err)
	}
	q := agentskills.QuarantineDir(cfg)
	waitFor(t, "quarantine cleanup", func() bool { e, _ := os.ReadDir(q); return len(e) == 0 })
	if _, err := os.Stat(filepath.Join(ws, ".agents", "skills", "notes")); !os.IsNotExist(err) {
		t.Error("an approved skill was installed while the audit log could not be written")
	}
	if got, _ := svc.Get(a.ID); got.Status != approvals.Approved || got.ConsumedBy != "" {
		t.Errorf("approval after the refused install = %s used by %q, want approved and unused", got.Status, got.ConsumedBy)
	}

	// Control: the same install with a working audit log.
	ws2, cfg2 := t.TempDir(), t.TempDir()
	logPath := filepath.Join(t.TempDir(), "audit.log")
	al, err := audit.NewLog(logPath, []byte("disposable-test-audit-key-skill"))
	if err != nil {
		t.Fatal(err)
	}
	b2 := newSkillsBackend(ws2, cfg2, svc, al, nil)
	res2, err := b2.PrepareInstall(context.Background(), src, "skill-install-d19b", "p-owner")
	if err != nil {
		t.Fatal(err)
	}
	a2, _ := svc.Get(res2.ApprovalID)
	if _, err := svc.Decide(context.Background(), a2.ID, approvals.Decision{Approve: true, ActionHash: a2.ActionHash, Decider: approvals.Decider{PrincipalID: "p-owner", Channel: "dashboard"}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the install", func() bool {
		_, err := os.Stat(filepath.Join(ws2, ".agents", "skills", "notes", "SKILL.md"))
		return err == nil
	})
	waitFor(t, "the outcome record", func() bool { raw, _ := os.ReadFile(logPath); return strings.Contains(string(raw), "skill.installed") })
	raw, _ := os.ReadFile(logPath)
	if i, j := strings.Index(string(raw), "skill.install.intent"), strings.Index(string(raw), "skill.installed"); i < 0 || i > j {
		t.Errorf("audit log: intent at %d, outcome at %d; want the intent first", i, j)
	}
	if got, _ := svc.Get(a2.ID); got.ConsumedBy == "" {
		t.Errorf("approval after the install = %+v, want it used", got)
	}
}
