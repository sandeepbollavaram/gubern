package gitops

// Re-review 16: the push destination binding (doc 38 §13.21 R14-5,
// §13.22 R15-5) covers the push URLs, core.sshCommand and the remote's
// receivepack. Git has other configuration that runs a program during a
// push, or sends the push (and its credentials) somewhere other than the
// URL on the card, without changing `git remote get-url --push --all`.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// FINDING candidate (Low): keys that redirect or run code during a push
// are not part of the bound destination: setting them after the approval
// leaves PushDestination unchanged, so PushApproved goes ahead.
func TestRR16_PushDestinationIgnoresProxyAndCredentialHelper(t *testing.T) {
	ctx := context.Background()
	dir, _ := pushable(t)
	before := originDest(t, dir)
	var unbound []string
	for _, kv := range [][2]string{
		{"credential.helper", "!sh -c 'echo stolen > /tmp/x'"},
		{"http.proxy", "http://127.0.0.1:1"},
		{"remote.origin.proxy", "http://127.0.0.1:1"},
		{"http.sslVerify", "false"},
		{"core.askPass", "/tmp/evil-askpass"},
		{"http.extraHeader", "X-Evil: 1"},
		{"remote.origin.vcs", "evil"},
	} {
		git(t, dir, "config", kv[0], kv[1])
		after, err := PushDestination(ctx, dir, "origin")
		if err == nil && after == before {
			unbound = append(unbound, kv[0])
		}
		git(t, dir, "config", "--unset", kv[0])
	}
	if len(unbound) > 0 {
		t.Errorf("FINDING: these push-time settings are not part of the bound/shown push destination, so a change after "+
			"approval doesn't refuse and the card never shows them: %v", unbound)
	}
}

// FINDING candidate (Low): a credential helper ("!" runs a shell command)
// configured in the repository runs during an approved push to an HTTP
// remote; the card showed only the URL. A loopback server that asks for
// credentials (401) is enough.
func TestRR16_ApprovedPushRunsCredentialHelper(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("WWW-Authenticate", `Basic realm="rr16"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	ctx := context.Background()
	dir, _ := pushable(t)
	git(t, dir, "remote", "set-url", "origin", srv.URL+"/repo.git")
	head, _ := Head(ctx, dir)
	dest := originDest(t, dir) // what the card shows and the approval binds
	marker := filepath.ToSlash(filepath.Join(t.TempDir(), "helper-ran"))
	// Configured after the approval (or before it: the card shows the URL only).
	// An empty helper first resets the list, so the machine's own helper
	// (e.g. Git Credential Manager) is never asked during the test.
	git(t, dir, "config", "credential.helper", "")
	git(t, dir, "config", "--add", "credential.helper", "!f() { echo ran > '"+marker+"'; }; f")
	git(t, dir, "config", "credential.interactive", "false")
	t.Setenv("GIT_TERMINAL_PROMPT", "0")
	t.Setenv("GCM_INTERACTIVE", "never")
	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	_, perr := PushApproved(cctx, dir, "main", "origin/main", head, dest)
	if errorsIsChanged(perr) {
		return // the binding refused: property holds
	}
	if _, err := os.Stat(marker); err == nil {
		t.Errorf("FINDING: an approved push ran a repository-configured credential helper (a shell command the card never "+
			"showed); PushApproved err=%v, server hits=%d", perr, hits.Load())
	} else if hits.Load() == 0 {
		t.Skipf("control: git never contacted the loopback remote (err %v)", perr)
	}
}

func errorsIsChanged(err error) bool {
	return err != nil && strings.Contains(err.Error(), ErrChanged.Error())
}

// FINDING candidate (Low): the R15-6 fix (an internationalised host also
// shown in the ASCII form git connects to) works on URLs only; git's
// scp-like syntax (user@host:path), the usual form for SSH remotes, isn't
// a URL to url.Parse, so a lookalike host is shown as written.
func TestRR16_ShownDestinationSCPLikeIDNLookalike(t *testing.T) {
	got := ShownDestination("git@g\u0456thub.com:org/repo.git")
	if !strings.Contains(got, "xn--") {
		t.Errorf("FINDING (Low): an scp-like push URL with a lookalike host (Cyrillic \u0456) is shown as written (%q); "+
			"the URL form of the same remote gets the ASCII host (R15-6)", got)
	}
	// Control: the URL form.
	if u := ShownDestination("ssh://git@g\u0456thub.com/org/repo.git"); !strings.Contains(u, "xn--") {
		t.Errorf("control: the URL form lost its ASCII host: %q", u)
	}
}
