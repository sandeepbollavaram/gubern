package gitops

// Re-review 15: can the bound push destination (doc 38 §13.21 R14-5) be
// evaded after the approval? And does an approved push run code the card
// never showed?

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/gitsafe"
)

// Property: a pushInsteadOf rewrite added after the approval changes the
// resolved destination, so PushApproved refuses.
func TestRR15_PushInsteadOfAfterApprovalRefused(t *testing.T) {
	ctx := context.Background()
	dir, remote := pushable(t)
	head, _ := Head(ctx, dir)
	dest := originDest(t, dir)
	evil := t.TempDir()
	gitsafe.AllowLocalRemotesForTest(t) // the remote is a local bare repository (R8-2)
	git(t, evil, "init", "-q", "--bare", "-b", "main")
	git(t, dir, "config", "url."+filepath.ToSlash(evil)+".pushInsteadOf", remote)
	git(t, dir, "config", "url."+filepath.ToSlash(evil)+".insteadOf", remote)
	if _, err := PushApproved(ctx, dir, "main", "origin/main", head, dest); !errors.Is(err, ErrChanged) {
		t.Errorf("FINDING: a (push)insteadOf rewrite added after approval was not refused (err %v); evil main=%q", err,
			gitMaybe(evil, "rev-parse", "main"))
	}
}

// Property: a second push URL added after approval is refused.
func TestRR15_SecondPushURLAfterApprovalRefused(t *testing.T) {
	ctx := context.Background()
	dir, remote := pushable(t)
	head, _ := Head(ctx, dir)
	dest := originDest(t, dir)
	evil := t.TempDir()
	gitsafe.AllowLocalRemotesForTest(t) // the remote is a local bare repository (R8-2)
	git(t, evil, "init", "-q", "--bare", "-b", "main")
	git(t, dir, "remote", "set-url", "--add", "--push", "origin", remote)
	git(t, dir, "remote", "set-url", "--add", "--push", "origin", evil)
	if _, err := PushApproved(ctx, dir, "main", "origin/main", head, dest); !errors.Is(err, ErrChanged) {
		t.Errorf("FINDING: a second push URL added after approval was not refused (err %v)", err)
	}
}

// FINDING candidate (Low): the approved push runs the repository's
// pre-push hook (and would honour core.sshCommand / remote.*.receivepack),
// code the push card never shows; the checkpoint path disables hooks
// (core.hooksPath=NUL), the push does not.
func TestRR15_ApprovedPushRunsRepoHook(t *testing.T) {
	ctx := context.Background()
	dir, _ := pushable(t)
	head, _ := Head(ctx, dir)
	dest := originDest(t, dir)
	marker := filepath.Join(t.TempDir(), "hook-ran")
	hook := "#!/bin/sh\necho ran > '" + filepath.ToSlash(marker) + "'\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, ".git", "hooks", "pre-push"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := PushApproved(ctx, dir, "main", "origin/main", head, dest); err != nil {
		t.Fatalf("push: %v", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Errorf("FINDING: PushApproved ran the repository's pre-push hook (%s): an approved push executes repository-controlled "+
			"code that its card doesn't show (hooks are disabled for checkpoints, not for the push)", runtime.GOOS)
	}
}

func gitMaybe(dir string, args ...string) string {
	out, _ := run(context.Background(), dir, 0x7fffffff, args...)
	return out
}

// FINDING candidate (Low): the push card shows an internationalised host
// as Unicode, so a lookalike (Cyrillic "і" in "gіthub.com") reads as the
// real host; the browser card shows such hosts in ASCII (doc 38 §13.20 R13-2).
func TestRR15_ShownDestinationIDNLookalike(t *testing.T) {
	got := ShownDestination("https://g\u0456thub.com/org/repo.git")
	if !strings.Contains(got, "xn--") {
		t.Errorf("FINDING: the push card shows a lookalike host as written (%q), not in the ASCII form git/curl resolves; "+
			"a person reads it as github.com", got)
	}
}

// FINDING candidate (Low): credentials in a push URL that are not userinfo
// (a query token) reach the card, the approvals store and every channel.
func TestRR15_ShownDestinationQueryToken(t *testing.T) {
	got := ShownDestination("https://example.test/org/repo.git?access_token=ghp_SECRETSECRET")
	if strings.Contains(got, "ghp_SECRETSECRET") {
		t.Errorf("FINDING: a token in the push URL's query is shown on the card: %q", got)
	}
	if g := ShownDestination("https://user:ghp_SECRET2@example.test/r.git"); strings.Contains(g, "ghp_SECRET2") {
		t.Errorf("control: userinfo credentials shown: %q", g)
	}
}
