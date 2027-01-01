//go:build integration

package integration

import (
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/testutil"
)

// TestHarness_NeverTalksToAServerOnTheDefaultPort plants an impostor
// management API on :9090 (all interfaces, the way a developer's own
// `gubern start` binds it) and drives a full test-server lifecycle: start,
// health, CLI status, stop, and a server-less stop and status. The harness
// must talk only to its own server, and the impostor must see no traffic.
//
// Before R1 the harness bound every test server to 127.0.0.1:9090. On Windows
// that bind succeeds next to a :9090 listener and shadows it, and the
// server-less checks dialled :9090 directly, so a running dev server made four
// tests fail and received their requests.
func TestHarness_NeverTalksToAServerOnTheDefaultPort(t *testing.T) {
	var hits atomic.Int64
	impostor := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","cluster_name":"impostor"}`))
	})}
	ln, err := net.Listen("tcp", ":9090")
	if err != nil {
		// Something already holds :9090 (often the developer's own server).
		// The isolation checks below still apply; only the hit count can't
		// be observed.
		t.Logf(":9090 is already in use (%v); checking isolation without counting", err)
	} else {
		go func() { _ = impostor.Serve(ln) }()
		t.Cleanup(func() { _ = impostor.Close() })
	}

	bin := testutil.BuildBinary(t)
	cfg := testutil.WriteTestConfig(t, testutil.MinimalConfig)
	p := testutil.StartVortex(t, bin, cfg)

	if strings.HasSuffix(p.APIAddr, ":9090") {
		t.Fatalf("test server was given the default port: %s", p.APIAddr)
	}
	if got := p.Health(t)["cluster_name"]; got != "test-cluster" {
		t.Fatalf("health answered by %v, want this test's server (test-cluster)", got)
	}
	if out, code := p.Run(t, "status"); code != 0 || !strings.Contains(out, "running") {
		t.Fatalf("status of the test server: exit %d\n%s", code, out)
	}
	p.Stop(t)

	// Server-less commands must not reach the impostor either.
	if out, code := testutil.RunBinary(t, bin, "stop"); code != 0 || !strings.Contains(out, "not running") {
		t.Fatalf("stop with no test server running: exit %d\n%s", code, out)
	}
	if out, code := testutil.RunBinary(t, bin, "status"); code != 1 || !strings.Contains(out, "not running") {
		t.Fatalf("status with no test server running: exit %d\n%s", code, out)
	}

	if ln != nil {
		if n := hits.Load(); n != 0 {
			t.Fatalf("the server on :9090 received %d request(s) from the harness", n)
		}
	}
}
