package gitops

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/gitsafe"
)

// pushable returns a repository with an origin/main upstream and one
// unpushed commit, plus the bare remote.
func pushable(t *testing.T) (dir, remote string) {
	t.Helper()
	remote = t.TempDir()
	gitsafe.AllowLocalRemotesForTest(t) // the remote is a local bare repository (R8-2)
	git(t, remote, "init", "-q", "--bare", "-b", "main")
	dir = repo(t)
	git(t, dir, "remote", "add", "origin", remote)
	git(t, dir, "push", "-q", "-u", "origin", "main")
	_ = os.WriteFile(filepath.Join(dir, "b.txt"), []byte("b\n"), 0o644)
	if _, err := Commit(context.Background(), dir, "b", nil); err != nil {
		t.Fatal(err)
	}
	return dir, remote
}

func TestPushApproved_PushesTheApprovedCommit(t *testing.T) {
	ctx := context.Background()
	dir, remote := pushable(t)
	head, err := Head(ctx, dir)
	if err != nil || !isFullHash(head) {
		t.Fatalf("head = %q, %v", head, err)
	}
	if _, err := PushApproved(ctx, dir, "main", "origin/main", head, originDest(t, dir)); err != nil {
		t.Fatal(err)
	}
	if got := git(t, remote, "rev-parse", "main"); got != head {
		t.Fatalf("remote main = %s, want %s", got, head)
	}
}

// R3 action-bound approvals: a commit made after the approval must not be
// pushed under it, and nothing at all is pushed.
func TestPushApproved_RefusesWhenHeadMovedAfterApproval(t *testing.T) {
	ctx := context.Background()
	dir, remote := pushable(t)
	approved, _ := Head(ctx, dir)
	before := git(t, remote, "rev-parse", "main")

	_ = os.WriteFile(filepath.Join(dir, "c.txt"), []byte("sneaky\n"), 0o644)
	if _, err := Commit(ctx, dir, "added after approval", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := PushApproved(ctx, dir, "main", "origin/main", approved, originDest(t, dir)); !errors.Is(err, ErrChanged) {
		t.Fatalf("err = %v, want ErrChanged", err)
	}
	if got := git(t, remote, "rev-parse", "main"); got != before {
		t.Fatalf("remote moved to %s; nothing should have been pushed", got)
	}
}

func TestPushApproved_RefusesOtherBranchOrUpstream(t *testing.T) {
	ctx := context.Background()
	dir, remote := pushable(t)
	head, _ := Head(ctx, dir)
	before := git(t, remote, "rev-parse", "main")

	git(t, dir, "checkout", "-q", "-b", "other")
	if _, err := PushApproved(ctx, dir, "main", "origin/main", head, originDest(t, dir)); !errors.Is(err, ErrChanged) {
		t.Fatalf("other branch: err = %v, want ErrChanged", err)
	}
	git(t, dir, "checkout", "-q", "main")
	if _, err := PushApproved(ctx, dir, "main", "origin/elsewhere", head, originDest(t, dir)); !errors.Is(err, ErrChanged) {
		t.Fatalf("other upstream: err = %v, want ErrChanged", err)
	}
	if got := git(t, remote, "rev-parse", "main"); got != before {
		t.Fatalf("remote moved to %s", got)
	}
}

func TestPushApproved_RejectsMalformedHead(t *testing.T) {
	dir, _ := pushable(t)
	for _, h := range []string{"", "abc123", "--upload-pack=x", "ZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZZ"} {
		if _, err := PushApproved(context.Background(), dir, "main", "origin/main", h, originDest(t, dir)); !errors.Is(err, ErrChanged) {
			t.Errorf("head %q: err = %v, want ErrChanged", h, err)
		}
	}
}

// originDest is origin's push destination, as an approval binds it.
func originDest(t *testing.T, dir string) string {
	t.Helper()
	d, err := PushDestination(context.Background(), dir, "origin")
	if err != nil || d == "" {
		t.Fatalf("push destination = %q, %v", d, err)
	}
	return d
}

// A push URL changed after the approval (doc 38 §13.21 R14-5): refused,
// nothing pushed anywhere.
func TestPushApproved_RefusesChangedDestination(t *testing.T) {
	ctx := context.Background()
	dir, remote := pushable(t)
	head, _ := Head(ctx, dir)
	approved := originDest(t, dir)
	other := t.TempDir()
	gitsafe.AllowLocalRemotesForTest(t) // the remote is a local bare repository (R8-2)
	git(t, other, "init", "--bare", "-q")
	git(t, dir, "config", "remote.origin.pushurl", other)
	before := git(t, remote, "rev-parse", "main")
	if _, err := PushApproved(ctx, dir, "main", "origin/main", head, approved); !errors.Is(err, ErrChanged) {
		t.Fatalf("err = %v, want ErrChanged", err)
	}
	if got := git(t, remote, "rev-parse", "main"); got != before {
		t.Fatalf("remote moved to %s", got)
	}
}

func TestShownDestination_HidesCredentials(t *testing.T) {
	got := ShownDestination("https://user:tok123@example.test/r.git\n/srv/repo.git")
	if strings.Contains(got, "tok123") || !strings.Contains(got, "example.test/r.git") || !strings.Contains(got, "/srv/repo.git") {
		t.Fatalf("shown = %q", got)
	}
}
