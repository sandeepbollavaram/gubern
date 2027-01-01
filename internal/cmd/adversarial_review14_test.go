package cmd

// Re-review 14 (independent, fresh context). Policy 5: the card shows the
// complete action, or the action is refused; the action hash binds what
// was shown.
//   - The configuration change card: a diff too large for lineDiff's table
//     (len(old lines) * len(new lines) > 4,000,000) is replaced by
//     "(N → M lines; too large to diff here)", and the approval is opened
//     anyway: the person approves a configuration they can't see.
//     (TestRR12_ConfigChangeCardClipsDiff covered the clipped branch only.)
//   - The Git push card names the remote ("origin/main"), not where it
//     pushes; the action hash binds the remote's name, not its URL or
//     pushurl, so a push approved for "origin" goes wherever origin's push
//     URL points at push time.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/gitops"

	"github.com/sandeepbollavaram/vortex/internal/gitsafe"
)

func TestRR14_ConfigChangeTooLargeToDiffIsApprovable(t *testing.T) {
	svc := rr12Service(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "gubern.cue")
	var cur, next strings.Builder
	cur.WriteString(configV1)
	for i := 0; i < 2100; i++ {
		cur.WriteString("// note " + itoa(i) + "\n")
	}
	// One meaningful change, hidden among 2100 unchanged comment lines.
	next.WriteString(strings.Replace(cur.String(), `name: "maint"`, `name: "rr14-changed"`, 1))
	if err := os.WriteFile(path, []byte(cur.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	m := configMaintenance{path: path, approvals: svc}
	id, err := m.ProposeConfig(context.Background(), next.String(), "s1", "owner")
	if err != nil {
		t.Logf("the large change was refused (property holds): %v", err)
		return
	}
	a, err := svc.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Cancel(a.ID, "test done") })
	if !strings.Contains(rr12Card(a), "rr14-changed") {
		t.Errorf("FINDING: a configuration change is open for approval with a card that doesn't show it: preview %q. "+
			"Approved, the unseen configuration is applied (shown, or refused: §13.18)", a.Preview)
	}
}

func rr14Git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=rr14", "-c", "user.email=rr14@example.invalid",
		"-c", "commit.gpgsign=false", "-c", "init.defaultBranch=main"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestRR14_GitPushCardDoesNotBindDestination(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("NOT TESTED: git not found")
	}
	approved, other, work := t.TempDir(), t.TempDir(), t.TempDir()
	gitsafe.AllowLocalRemotesForTest(t) // the remote is a local bare repository (R8-2)
	rr14Git(t, approved, "init", "--bare", "-q")
	rr14Git(t, other, "init", "--bare", "-q")
	rr14Git(t, work, "init", "-q")
	rr14Git(t, work, "checkout", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(work, "a.txt"), []byte("a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rr14Git(t, work, "add", "a.txt")
	rr14Git(t, work, "commit", "-q", "-m", "first")
	rr14Git(t, work, "remote", "add", "origin", approved)
	rr14Git(t, work, "push", "-q", "-u", "origin", "main")
	if err := os.WriteFile(filepath.Join(work, "b.txt"), []byte("b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rr14Git(t, work, "add", "b.txt")
	rr14Git(t, work, "commit", "-q", "-m", "second")

	ctx := context.Background()
	st, err := gitops.Read(ctx, work)
	if err != nil {
		t.Fatal(err)
	}
	head, err := gitops.Head(ctx, work)
	if err != nil {
		t.Fatal(err)
	}
	plan := pushPlan{dir: work, workspace: "ws", branch: st.Branch, upstream: st.Upstream, head: head}
	// Fixed (doc 38 §13.21 R14-5): the plan carries the resolved destination.
	plan.dest, _ = gitops.PushDestination(ctx, work, "origin")
	act := pushAction(plan, st)
	card := act.Description + "\n" + act.Command + "\n" + act.Preview
	hash := approvals.HashAction(act)

	// After the approval: origin's push URL now points elsewhere (one
	// config line; fetch URL and the remote's name unchanged).
	rr14Git(t, work, "config", "remote.origin.pushurl", other)
	st2, _ := gitops.Read(ctx, work)
	plan2 := plan // rebuilt from the repository now, as Recover does
	plan2.dest, _ = gitops.PushDestination(ctx, work, "origin")
	if approvals.HashAction(pushAction(plan2, st2)) != hash {
		t.Logf("the rebuilt action no longer matches (property holds for the hash)")
		return
	}
	if _, err := gitops.PushApproved(ctx, work, plan.branch, plan.upstream, plan.head, plan.dest); err != nil {
		t.Logf("PushApproved refused: %v (property holds)", err)
		return
	}
	got := rr14Git(t, other, "rev-parse", "refs/heads/main")
	if got == head {
		t.Errorf("FINDING: the push approved on the card %q went to %s, a destination the card never showed and the action "+
			"hash doesn't bind (only the remote's name \"origin\" is bound; its URL/pushurl is read at push time)",
			strings.ReplaceAll(card, "\n", " | "), other)
	}
}
