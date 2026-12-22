package gitops

// Re-review 18 (independent, fresh context): can the push destination an
// approval binds be evaded by git settings that are neither bound nor
// shown? R14-5..R17-5 bound the push URLs (pushurl and insteadOf applied by
// `git remote get-url --push --all`), the programs a push runs
// (core.sshCommand, receivepack, remote helper, credential helpers,
// askPass, gitProxy) and the connection settings (proxy, sslVerify,
// sslCAInfo/Cert/Key, extraHeader, cookieFile; plain and URL-scoped).

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

// FINDING candidate (Low): settings that still change where a push
// connects, which certificate authorities it trusts, or which other
// repositories it pushes, without changing PushDestination.
func TestRR18_PushDestinationIgnoresResolveCAPathAndSubmoduleSettings(t *testing.T) {
	ctx := context.Background()
	dir, _ := pushable(t)
	git(t, dir, "remote", "set-url", "origin", "https://git.example/org/repo.git")
	before := originDest(t, dir)
	var unbound []string
	for _, kv := range [][2]string{
		// DNS override: the same URL, another IP (curl's --resolve).
		{"http.curloptResolve", "git.example:443:203.0.113.9"},
		{"http.https://git.example/.curloptResolve", "git.example:443:203.0.113.9"},
		// A directory of trusted CAs (sslCAInfo, the file form, is bound).
		{"http.sslCAPath", "/tmp/evil-cas"},
		{"http.https://git.example/.sslCAPath", "/tmp/evil-cas"},
		// The proxy's own TLS trust and the TLS backend.
		{"http.proxySSLCAInfo", "/tmp/evil-ca.pem"},
		{"http.sslBackend", "openssl"},
		// Pushes every submodule's commits to the submodule's own remote.
		{"push.recurseSubmodules", "on-demand"},
		// Runs gpg.program during the push when the server asks.
		{"push.gpgSign", "if-asked"},
		{"gpg.program", "/tmp/evil-gpg"},
		// Changes how core.sshCommand / ssh is driven.
		{"ssh.variant", "simple"},
		// Control: bound since R16-3.
		{"http.proxy", "http://127.0.0.1:1"},
	} {
		git(t, dir, "config", kv[0], kv[1])
		after, err := PushDestination(ctx, dir, "origin")
		if err == nil && after == before {
			unbound = append(unbound, kv[0])
		}
		git(t, dir, "config", "--unset", kv[0])
	}
	// Fixed (doc 38 §13.25 R18-1): these are forced on the approved push
	// itself (no submodule pushes, no signing), so they need no binding.
	forced := map[string]bool{"push.recurseSubmodules": true, "push.gpgSign": true, "gpg.program": true}
	var still []string
	for _, k := range unbound {
		if k == "http.proxy" {
			t.Fatal("control: http.proxy should be bound (R16-3)")
		}
		if !forced[k] {
			still = append(still, k)
		}
	}
	unbound = still
	if len(unbound) > 0 {
		t.Errorf("FINDING (Low): these push-time settings are neither bound nor shown, so setting them after the "+
			"approval doesn't refuse the push (connection target, CA trust, extra destinations, programs run): %v", unbound)
	}
}

// FINDING candidate (Low): an approved push to http://git.rr18.invalid
// is sent to another address by http.curloptResolve set after the
// approval; the bound destination still matches, so PushApproved runs.
func TestRR18_ApprovedPushRedirectedByCurloptResolve(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "nope", http.StatusForbidden)
	}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))

	ctx := context.Background()
	dir, _ := pushable(t)
	// The card shows (and binds) a host that doesn't resolve at all.
	shown := fmt.Sprintf("http://git.rr18.invalid:%s/org/repo.git", port)
	git(t, dir, "remote", "set-url", "origin", shown)
	head, _ := Head(ctx, dir)
	approved := originDest(t, dir)
	if strings.Contains(approved, "127.0.0.1") {
		t.Fatalf("control: the approved destination already names the test server: %q", approved)
	}

	// After the approval: the same URL now connects to 127.0.0.1 (the test
	// server stands in for an attacker's host).
	git(t, dir, "config", "http.curloptResolve", "git.rr18.invalid:"+port+":127.0.0.1")
	_, err := PushApproved(ctx, dir, "main", "origin/main", head, approved)
	if errors.Is(err, ErrChanged) {
		return // bound: the push was refused
	}
	if n := hits.Load(); n > 0 {
		u, _ := url.Parse(shown)
		t.Errorf("FINDING (Low): the approved push to %s (destination bound and shown as %q) connected to 127.0.0.1 "+
			"(%d requests) because http.curloptResolve, set after the approval, is not part of the bound destination; err=%v",
			u.Host, approved, n, err)
	} else {
		t.Logf("push did not reach the test server (git may not support curloptResolve here): err=%v", err)
	}
}
