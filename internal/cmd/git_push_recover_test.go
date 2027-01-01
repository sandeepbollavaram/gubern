package cmd

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/audit"
	"github.com/sandeepbollavaram/vortex/internal/gitops"

	"github.com/sandeepbollavaram/vortex/internal/gitsafe"
)

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// pushRepo returns a repository with an origin/main upstream, one unpushed
// commit, and the bare remote.
func pushRepo(t *testing.T) (dir, remote string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	remote, dir = t.TempDir(), t.TempDir()
	gitsafe.AllowLocalRemotesForTest(t) // the remote is a local bare repository (R8-2)
	gitIn(t, remote, "init", "-q", "--bare", "-b", "main")
	gitIn(t, dir, "init", "-q", "-b", "main")
	gitIn(t, dir, "config", "user.email", "t@example.com")
	gitIn(t, dir, "config", "user.name", "T")
	gitIn(t, dir, "config", "commit.gpgsign", "false")
	_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644)
	gitIn(t, dir, "add", ".")
	gitIn(t, dir, "commit", "-q", "-m", "a")
	gitIn(t, dir, "remote", "add", "origin", remote)
	gitIn(t, dir, "push", "-q", "-u", "origin", "main")
	_ = os.WriteFile(filepath.Join(dir, "b.txt"), []byte("b\n"), 0o644)
	gitIn(t, dir, "add", ".")
	gitIn(t, dir, "commit", "-q", "-m", "b")
	return dir, remote
}

func pushService(t *testing.T) *approvals.Service {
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

// leftBehind creates a push approval the way RequestPush does, without a
// waiter: what a process that died before acting on it leaves in the store.
func leftBehind(t *testing.T, svc *approvals.Service, dir string) approvals.Approval {
	t.Helper()
	ctx := context.Background()
	st, err := gitops.Read(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	head, err := gitops.Head(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	plan := pushPlan{dir: dir, workspace: "ws", branch: st.Branch, upstream: st.Upstream, head: head}
	plan.dest, _ = gitops.PushDestination(ctx, dir, "origin") // bound like RequestPush (doc 38 §13.21 R14-5)
	a, err := svc.Create(ctx, approvals.CreateRequest{SessionID: "git-push-x", Risk: "HIGH RISK", Workspace: dir, Action: pushAction(plan, st)})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func approve(t *testing.T, svc *approvals.Service, a approvals.Approval) {
	t.Helper()
	if _, err := svc.Decide(context.Background(), a.ID, approvals.Decision{Approve: true, ActionHash: a.ActionHash,
		Decider: approvals.Decider{PrincipalID: "owner", Channel: "api"}}); err != nil {
		t.Fatal(err)
	}
}

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// R3 G-6: an approved push whose process died before acting on it is pushed
// at the next start, exactly once.
func TestGitPushRecover_ApprovedPushRunsOnceAfterRestart(t *testing.T) {
	dir, remote := pushRepo(t)
	svc := pushService(t)
	a := leftBehind(t, svc, dir)
	approve(t, svc, a)
	head := gitIn(t, dir, "rev-parse", "HEAD")

	b := gitPushBackend{approvals: svc, log: quietLog()}
	b.Recover(context.Background())
	if got := gitIn(t, remote, "rev-parse", "main"); got != head {
		t.Fatalf("remote main = %s, want the approved %s", got, head)
	}
	if got, _ := svc.Get(a.ID); got.ConsumedBy == "" {
		t.Error("the approval wasn't marked used")
	}
	// A second start finds nothing to do (and a new local commit isn't sent).
	_ = os.WriteFile(filepath.Join(dir, "c.txt"), []byte("c\n"), 0o644)
	gitIn(t, dir, "add", ".")
	gitIn(t, dir, "commit", "-q", "-m", "c")
	b.Recover(context.Background())
	if got := gitIn(t, remote, "rev-parse", "main"); got != head {
		t.Fatalf("second recovery pushed again: remote main = %s", got)
	}
}

// The repository moved between the approval and the restart: nothing is
// pushed, and the approval is used up so it isn't retried forever.
func TestGitPushRecover_ChangedRepositoryIsRefused(t *testing.T) {
	dir, remote := pushRepo(t)
	svc := pushService(t)
	a := leftBehind(t, svc, dir)
	approve(t, svc, a)
	before := gitIn(t, remote, "rev-parse", "main")
	_ = os.WriteFile(filepath.Join(dir, "sneaky.txt"), []byte("x\n"), 0o644)
	gitIn(t, dir, "add", ".")
	gitIn(t, dir, "commit", "-q", "-m", "after approval")

	gitPushBackend{approvals: svc, log: quietLog()}.Recover(context.Background())
	if got := gitIn(t, remote, "rev-parse", "main"); got != before {
		t.Fatalf("a changed repository was pushed: remote main = %s", got)
	}
	if got, _ := svc.Get(a.ID); got.ConsumedBy == "" {
		t.Error("the refused approval stays usable")
	}
}

// A push still waiting for its decision gets its waiter back: approving it
// after the restart pushes.
func TestGitPushRecover_PendingPushIsWaitedForAgain(t *testing.T) {
	dir, remote := pushRepo(t)
	svc := pushService(t)
	a := leftBehind(t, svc, dir)
	head := gitIn(t, dir, "rev-parse", "HEAD")

	gitPushBackend{approvals: svc, log: quietLog()}.Recover(context.Background())
	time.Sleep(50 * time.Millisecond) // let the re-armed waiter subscribe
	approve(t, svc, a)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if gitIn(t, remote, "rev-parse", "main") == head {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("approving the recovered pending push didn't push")
}

// Decision D19: an approved push whose audit record can't be written isn't
// run, and its approval stays usable for a later attempt.
func TestGitPush_RefusedWhileAuditIsDown(t *testing.T) {
	dir, remote := pushRepo(t)
	svc := pushService(t)
	a := leftBehind(t, svc, dir)
	approve(t, svc, a)
	before := gitIn(t, remote, "rev-parse", "main")

	logPath := filepath.Join(t.TempDir(), "audit.log")
	al, err := audit.NewLog(logPath, []byte("k"))
	if err != nil {
		t.Fatal(err)
	}
	_ = al.Append(context.Background(), "t", "setup", "x", nil)
	_ = os.Chmod(logPath, 0o444)
	t.Cleanup(func() { _ = os.Chmod(logPath, 0o644) })
	if al.Append(context.Background(), "t", "probe", "x", nil) == nil {
		t.Skip("this platform still lets the process write a read-only file")
	}

	gitPushBackend{approvals: svc, audit: al, log: quietLog()}.Recover(context.Background())
	if got := gitIn(t, remote, "rev-parse", "main"); got != before {
		t.Fatalf("an unrecorded push ran: remote main = %s", got)
	}
	if got, _ := svc.Get(a.ID); got.ConsumedBy != "" {
		t.Error("the approval was used up by a push that never ran")
	}
}
