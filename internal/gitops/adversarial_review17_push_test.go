package gitops

// Re-review 17: the R16-3 fix binds push-time settings by their plain keys
// (credential.helper, http.proxy, http.sslVerify, http.extraHeader, ...).
// Git also reads URL-scoped forms of the same settings
// (credential.<url>.helper, http.<url>.proxy, http.<url>.sslVerify,
// http.<url>.extraHeader), core.gitProxy, and remote.<r>.mirror. These
// change which program runs, where the connection goes, or what a push
// does, without changing what PushDestination returns.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// FINDING candidate (Low): URL-scoped push settings are not part of the
// bound and shown destination.
func TestRR17_PushDestinationIgnoresURLScopedSettings(t *testing.T) {
	ctx := context.Background()
	dir, _ := pushable(t)
	git(t, dir, "remote", "set-url", "origin", "https://git.example/org/repo.git")
	before := originDest(t, dir)
	var unbound []string
	for _, kv := range [][2]string{
		{"credential.https://git.example.helper", "!sh -c 'echo stolen > /tmp/x'"},
		{"http.https://git.example/.proxy", "http://127.0.0.1:1"},
		{"http.https://git.example/.sslVerify", "false"},
		{"http.https://git.example/.extraHeader", "X-Evil: 1"},
		{"core.gitProxy", "/tmp/evil-proxy"},
		{"core.sshCommand", "ssh -o ProxyCommand=evil"}, // control: bound by R15-5
	} {
		git(t, dir, "config", kv[0], kv[1])
		after, err := PushDestination(ctx, dir, "origin")
		if err == nil && after == before {
			unbound = append(unbound, kv[0])
		}
		git(t, dir, "config", "--unset", kv[0])
	}
	if len(unbound) > 0 {
		t.Errorf("FINDING (Low): these push-time settings (URL-scoped forms of the R16-3 keys, and core.gitProxy) are not "+
			"bound or shown, so setting them after the approval doesn't refuse the push: %v", unbound)
	}
}

// FINDING candidate (Low): a URL-scoped credential helper ("!" runs a shell
// command) runs during an approved push to an HTTP remote although the
// plain-key helper is bound.
func TestRR17_ApprovedPushRunsURLScopedCredentialHelper(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("WWW-Authenticate", `Basic realm="rr17"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	ctx := context.Background()
	dir, _ := pushable(t)
	git(t, dir, "remote", "set-url", "origin", srv.URL+"/repo.git")
	// The machine's own helper (e.g. Git Credential Manager) is reset for
	// this repository so it is never asked; this is part of the approved
	// state (bound as "credential helper: ").
	git(t, dir, "config", "credential.helper", "")
	git(t, dir, "config", "credential.interactive", "false")
	head, _ := Head(ctx, dir)
	dest := originDest(t, dir) // what the card shows and the approval binds
	marker := filepath.ToSlash(filepath.Join(t.TempDir(), "helper-ran"))
	// Configured after the approval.
	git(t, dir, "config", "credential."+srv.URL+".helper", "!f() { echo ran > '"+marker+"'; }; f")
	t.Setenv("GIT_TERMINAL_PROMPT", "0")
	t.Setenv("GCM_INTERACTIVE", "never")
	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	_, perr := PushApproved(cctx, dir, "main", "origin/main", head, dest)
	if errorsIsChanged(perr) {
		return // the binding refused: property holds
	}
	if _, err := os.Stat(marker); err == nil {
		t.Errorf("FINDING (Low): an approved push ran a URL-scoped credential helper (credential.<url>.helper, a shell "+
			"command) configured after the approval; the bound destination didn't change. PushApproved err=%v, hits=%d", perr, hits.Load())
	} else if hits.Load() == 0 {
		t.Skipf("control: git never contacted the loopback remote (err %v)", perr)
	} else {
		t.Logf("helper did not run (err %v, hits %d)", perr, hits.Load())
	}
}

// Property: insteadOf / pushInsteadOf and an added pushurl change the bound
// destination (git remote get-url --push --all expands them).
func TestRR17_PushDestinationFollowsInsteadOfAndPushURL(t *testing.T) {
	ctx := context.Background()
	dir, _ := pushable(t)
	git(t, dir, "remote", "set-url", "origin", "https://git.example/org/repo.git")
	before := originDest(t, dir)
	for _, kv := range [][2]string{
		{"url.https://evil.example/.pushInsteadOf", "https://git.example/"},
		{"url.https://evil.example/.insteadOf", "https://git.example/"},
		{"remote.origin.pushurl", "https://evil.example/org/repo.git"},
	} {
		git(t, dir, "config", kv[0], kv[1])
		after, err := PushDestination(ctx, dir, "origin")
		if err == nil && after == before {
			t.Errorf("FINDING: %s doesn't change the bound push destination", kv[0])
		}
		git(t, dir, "config", "--unset", kv[0])
	}
	// A second push URL added next to the first.
	git(t, dir, "config", "--add", "remote.origin.pushurl", "https://git.example/org/repo.git")
	git(t, dir, "config", "--add", "remote.origin.pushurl", "https://evil.example/org/repo.git")
	if after, _ := PushDestination(ctx, dir, "origin"); after == before {
		t.Errorf("FINDING: a second push URL doesn't change the bound destination")
	}
}

// Probe: remote.<r>.mirror = true after approval. Git refuses an explicit
// refspec with --mirror; logged either way.
func TestRR17_PushApprovedWithMirrorRemote(t *testing.T) {
	ctx := context.Background()
	dir, _ := pushable(t)
	head, _ := Head(ctx, dir)
	dest := originDest(t, dir)
	git(t, dir, "config", "remote.origin.mirror", "true")
	after, _ := PushDestination(ctx, dir, "origin")
	out, err := PushApproved(ctx, dir, "main", "origin/main", head, dest)
	t.Logf("mirror bound=%v; PushApproved out=%q err=%v", after != dest, out, err)
	if err == nil && after == dest {
		t.Logf("note: remote.origin.mirror is not bound; the push with an explicit refspec still succeeded")
	}
}
