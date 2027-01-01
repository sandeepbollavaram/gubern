//go:build integration

package integration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/testutil"
)

// Two real servers in one cluster, each with its own home, loopback address
// and name. What is written through the follower must hold on both, and the
// cluster's ports must take nothing from someone without the secret. Run for
// both ways of carrying a follower's writes.
func TestCluster_TwoServers(t *testing.T) {
	bin := getNetBinary(t)
	for _, transport := range []string{"http", "mtls"} {
		t.Run(transport, func(t *testing.T) { twoServers(t, bin, transport) })
	}
}

func twoServers(t *testing.T, bin, transport string) {
	hosts := []string{"127.0.0.1", "127.0.0.2"}
	if ln, err := net.Listen("tcp", hosts[1]+":0"); err != nil {
		t.Skipf("no second loopback address here: %v", err)
	} else {
		_ = ln.Close()
	}
	gossip, raftPort, forward := testutil.FreePort(t), testutil.FreePort(t), testutil.FreePort(t)
	cfg := testutil.WriteTestConfig(t, fmt.Sprintf(`cluster: {
	name: "two", nodes: ["127.0.0.1", "127.0.0.2"]
	gossip_port: %d, raft_port: %d
	forward_transport: %q, forward_port: %d
}
tls: { acme_email: "a@b.com", provider: "internal", min_version: "TLS1.2" }
routes: []
security: {}
secrets: {}
observability: { log_level: "info", log_sink: "stderr" }
`, gossip, raftPort, transport, forward))
	secret := strings.Repeat("5a", 32)
	members := make([]*testutil.VortexProcess, 2)
	apis := make([]string, 2)
	for i, host := range hosts {
		apis[i] = fmt.Sprintf("%s:%d", host, testutil.FreePort(t))
		env := []string{"GUBERN_CLUSTER_SECRET=" + secret, "GUBERN_CLUSTER_BIND=" + host, "GUBERN_NODE_NAME=member-" + fmt.Sprint(i)}
		if i == 0 {
			env = append(env, "GUBERN_BOOTSTRAP=true")
		}
		members[i] = testutil.StartVortexMember(t, bin, cfg, apis[i], env)
		defer members[i].Stop(t)
	}
	key := ownerKey(t, members[0])
	call := func(member int, method, path, key, body string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequest(method, "http://"+apis[member]+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, []byte(err.Error())
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}
	eventually := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(60 * time.Second); ; time.Sleep(300 * time.Millisecond) {
			if ok() {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("%s didn't happen.\nfollower log:\n%s", what, tail(members[1].Logs(), 4000))
			}
		}
	}

	// The first member's owner key works on the second: identities and keys
	// crossed over Raft.
	eventually("the owner's key reaching the second member", func() bool {
		code, _ := call(1, "GET", "/api/me", key, "")
		return code == http.StatusOK
	})
	// A key made through the follower works on both, and a revoked one on
	// neither.
	var made struct{ ID, Key string }
	eventually("making a key through the follower", func() bool {
		code, b := call(1, "POST", "/api/keys", key, `{"description":"made on the follower","roles":["viewer"]}`)
		if code == http.StatusBadRequest {
			t.Fatalf("follower write: %d %s", code, b)
		}
		if code/100 != 2 {
			t.Logf("follower write: %d %s", code, b)
			return false
		}
		var raw map[string]any
		_ = json.Unmarshal(b, &raw)
		made.ID, made.Key = fmt.Sprint(raw["id"]), fmt.Sprint(raw["secret"])
		return true
	})
	for i := range members {
		eventually(fmt.Sprintf("the new key working on member %d", i), func() bool {
			code, _ := call(i, "GET", "/api/me", made.Key, "")
			return code == http.StatusOK
		})
	}
	if code, b := call(1, "DELETE", "/api/keys/"+made.ID, key, ""); code/100 != 2 {
		t.Fatalf("revoking through the follower: %d %s", code, b)
	}
	for i := range members {
		eventually(fmt.Sprintf("the revoked key failing on member %d", i), func() bool {
			code, _ := call(i, "GET", "/api/me", made.Key, "")
			return code == http.StatusUnauthorized
		})
	}

	// The management API takes forwarded writes only in http mode, and never
	// unsigned.
	want := map[string]int{"http": http.StatusUnauthorized, "mtls": http.StatusNotFound}[transport]
	if code, _ := call(0, "POST", "/internal/cluster/apply", "", `{"store":"x"}`); code != want {
		t.Errorf("an unsigned forwarded write: %d, want %d", code, want)
	}
	// Raft answers nobody who doesn't speak TLS with the cluster's certificate.
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("%s:%d", hosts[0], raftPort), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_, _ = conn.Write(bytes.Repeat([]byte{0}, 64))
	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	if b, err := io.ReadAll(conn); err == nil && len(b) > 0 && b[0] != 21 { // 21: a TLS alert
		t.Errorf("the Raft port answered a plain connection: %x", b)
	}
}

func tail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

// ownerKey reads the key the server wrote on its first start.
func ownerKey(t *testing.T, p *testutil.VortexProcess) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(p.ConfigHome, "gubern", "tui-key"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}
