package cluster

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

func testForwardNode(t *testing.T, id string, secret []byte, now func() time.Time, logger *slog.Logger) (*Manager, *kvStore) {
	t.Helper()
	node, err := NewNodeConfig("s05.test", "127.0.0.1", freeUDPPort(t))
	if err != nil {
		t.Fatal(err)
	}
	node.NodeID = id
	store := newKV()
	m, err := NewManager(Config{
		Node: node, SecretKey: secret, Logger: logger, Bootstrap: id == "leader",
		RaftPort: testPort(t), ForwardPort: testPort(t),
		ForwardTransport: ForwardMTLS, ForwardClock: now, Stores: map[string]Applier{"kv": store},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := m.Shutdown(); err != nil {
			t.Error(err)
		}
	})
	// The production reconciler assumes one Raft port on separate hosts.
	// These two nodes share loopback, so add the actual voter address below.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	return m, store
}

func testLeaf(t *testing.T, f *forwardingTLS) *tls.Certificate {
	t.Helper()
	c, err := f.certificate()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func selfSigned(t *testing.T, valid *tls.Certificate) *tls.Certificate {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := *valid.Leaf
	tmpl.SerialNumber = big.NewInt(2)
	tmpl.PublicKey = pub
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func checkSensitive(t *testing.T, data []byte, values ...[]byte) {
	t.Helper()
	for _, v := range values {
		if bytes.Contains(data, v) || bytes.Contains(data, []byte(hex.EncodeToString(v))) || bytes.Contains(data, []byte(base64.StdEncoding.EncodeToString(v))) {
			t.Fatal("forwarding credentials exposed")
		}
	}
}

func TestForwardMTLS(t *testing.T) {
	var clock atomic.Int64
	clock.Store(time.Now().Unix())
	now := func() time.Time { return time.Unix(clock.Load(), 0) }
	seed := sha256.Sum256([]byte("synthetic S05 forwarding test input"))
	secret := seed[:]
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	leader, store := testForwardNode(t, "leader", secret, now, logger)
	follower, local := testForwardNode(t, "follower", secret, now, logger)
	if err := follower.gossip.Join([]string{leader.Members()[0].Addr}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return leader.liveMember("follower") && follower.liveMember("leader") }, "mutual gossip membership")
	if err := leader.raft.AddVoter("follower", follower.raft.Addr(), 0); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return follower.raft.LeaderID() == "leader" }, "raft leader")
	if !bytes.Equal(leader.identity.ca.Raw, follower.identity.ca.Raw) {
		t.Fatal("different cluster roots")
	}
	ctx := context.Background()
	propose := func(k string) error {
		_, err := follower.Replicator().Propose(ctx, "kv", "put", kvArgs{k, "forwarded"})
		return err
	}
	if err := propose("first"); err != nil {
		t.Fatal(err)
	}
	for _, kv := range []*kvStore{store, local} {
		if v, _ := kv.get("first"); v != "forwarded" {
			t.Fatal("forwarded value missing")
		}
	}
	addr := follower.forwardAddr("leader")
	endpoint := "https://" + addr + ApplyPath
	oldLeader := testLeaf(t, leader.identity)
	good := testLeaf(t, follower.identity)
	sensitive := [][]byte{secret, leader.identity.key.Seed(), leader.identity.key, oldLeader.Leaf.Raw, good.Leaf.Raw}
	request := func(t *testing.T, key, origin string, stamp time.Time) *http.Request {
		t.Helper()
		args, _ := json.Marshal(kvArgs{key, "accepted"})
		body, _ := json.Marshal(Command{Store: "kv", Op: "put", Node: origin, Args: args})
		r, err := http.NewRequest("POST", endpoint, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		ts := strconv.FormatInt(stamp.Unix(), 10)
		nonce := hex.EncodeToString(randBytes())
		r.Header.Set(hdrTime, ts)
		r.Header.Set(hdrNonce, nonce)
		r.Header.Set(hdrSig, forwardMAC(secret, "https", leader.rep.NodeID(), ts, nonce, body))
		return r
	}
	// Clone the exact request for controls so refusal cannot be attributed
	// to a malformed body, a bad signature or a consumed nonce.
	send := func(t *testing.T, r *http.Request, cert *tls.Certificate, plain bool) int {
		t.Helper()
		cfg := follower.identity.config("leader")
		cfg.GetClientCertificate = nil
		if cert != nil {
			cfg.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return cert, nil }
		}
		c := http.Client{Transport: &http.Transport{TLSClientConfig: cfg, DisableKeepAlives: true}, Timeout: 5 * time.Second}
		dup := r.Clone(ctx)
		if plain {
			dup.URL.Scheme = "http"
		}
		var err error
		dup.Body, err = r.GetBody()
		if err != nil {
			t.Fatal(err)
		}
		resp, err := c.Do(dup)
		if err != nil {
			checkSensitive(t, []byte(err.Error()), sensitive...)
			return 0
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		checkSensitive(t, body, sensitive...)
		if !plain && (resp.TLS == nil || resp.TLS.Version != tls.VersionTLS13) {
			t.Fatal("expected TLS 1.3")
		}
		return resp.StatusCode
	}
	check := func(t *testing.T, r *http.Request, key string) {
		t.Helper()
		if _, ok := store.get(key); ok {
			t.Fatal("rejected write applied")
		}
		if code := send(t, r, good, false); code != 200 {
			t.Fatalf("positive control returned %d", code)
		}
		if v, _ := store.get(key); v != "accepted" {
			t.Fatal("control was not applied")
		}
	}
	issue := func(secret []byte, domain, id string, at time.Time) *tls.Certificate {
		f, err := newForwardingTLS(secret, domain, id, func() time.Time { return at }, leader.liveMember)
		if err != nil {
			t.Fatal(err)
		}
		return testLeaf(t, f)
	}
	other := sha256.Sum256([]byte("unrelated cluster"))
	for _, tc := range []struct {
		name string
		cert *tls.Certificate
	}{
		{"foreign-ca", issue(other[:], "s05.test", "follower", now())},
		{"self-signed", selfSigned(t, good)},
		{"expired", issue(secret, "s05.test", "follower", now().Add(-25*time.Hour))},
		{"unknown-member", issue(secret, "s05.test", "stranger", now())},
		{"wrong-domain", issue(secret, "other.test", "follower", now())},
		{"no-client-cert", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := request(t, tc.name, "follower", now())
			if code := send(t, r, tc.cert, false); code != 0 {
				t.Fatalf("TLS admitted request, HTTP %d", code)
			}
			check(t, r, tc.name)
		})
	}
	t.Run("plaintext", func(t *testing.T) {
		r := request(t, "plaintext", "follower", now())
		if code := send(t, r, nil, true); code != 400 && code != 0 {
			t.Fatalf("plain HTTP returned %d", code)
		}
		check(t, r, "plaintext")
	})
	t.Run("management-disabled", func(t *testing.T) {
		r := request(t, "management", "follower", now())
		w := httptest.NewRecorder()
		leader.ApplyHandler().ServeHTTP(w, r)
		if w.Code != 404 {
			t.Fatalf("management returned %d", w.Code)
		}
		check(t, r, "management")
	})
	t.Run("signature-and-replay", func(t *testing.T) {
		r := request(t, "hmac", "follower", now())
		for _, h := range []string{hdrSig, hdrNonce} {
			bad := r.Clone(ctx)
			bad.Header.Set(h, strings.Repeat("0", len(r.Header.Get(h))))
			if code := send(t, bad, good, false); code != 401 {
				t.Fatalf("modified %s returned %d", h, code)
			}
		}
		check(t, r, "hmac")
		if code := send(t, r, good, false); code != 401 {
			t.Fatalf("replay returned %d", code)
		}
		for _, d := range []time.Duration{-61 * time.Second, 61 * time.Second} {
			if code := send(t, request(t, "skew", "follower", now().Add(d)), good, false); code != 401 {
				t.Fatalf("skew returned %d", code)
			}
		}
		check(t, request(t, "skew", "follower", now()), "skew")
	})
	t.Run("origin", func(t *testing.T) {
		if code := send(t, request(t, "origin", "leader", now()), good, false); code != 401 {
			t.Fatalf("false origin returned %d", code)
		}
		check(t, request(t, "origin", "follower", now()), "origin")
	})
	t.Run("wrong-leader", func(t *testing.T) {
		swap := func(leaf *tls.Certificate) {
			leader.identity.mu.Lock()
			leader.identity.leaf = leaf
			leader.identity.mu.Unlock()
		}
		swap(good) // valid live member, wrong server identity
		err := propose("wrong-leader")
		swap(oldLeader)
		if err == nil {
			t.Fatal("wrong server accepted")
		}
		checkSensitive(t, []byte(err.Error()), sensitive...)
		if _, ok := store.get("wrong-leader"); ok {
			t.Fatal("wrong leader received write")
		}
		if err := propose("wrong-leader"); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("tls-version", func(t *testing.T) {
		cfg := follower.identity.config("leader")
		cfg.MinVersion, cfg.MaxVersion = tls.VersionTLS12, tls.VersionTLS12
		if c, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", addr, cfg); err == nil {
			_ = c.Close()
			t.Fatal("TLS 1.2 accepted")
		}
		if err := propose("tls-version"); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("secure-redirect", func(t *testing.T) {
		var calls atomic.Int64
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
		}))
		srv.TLS = leader.identity.config("")
		// httptest expects a static certificate in addition to GetCertificate.
		srv.TLS.Certificates = []tls.Certificate{*oldLeader}
		srv.StartTLS()
		defer srv.Close()
		c := &http.Client{Transport: &http.Transport{TLSClientConfig: follower.identity.config("leader"), DisableKeepAlives: true}, Timeout: 5 * time.Second}
		_, err := sendForward(ctx, c, "https", srv.Listener.Addr().String(), "leader", secret, []byte("{}"), now())
		if err == nil || !strings.Contains(err.Error(), "307") || calls.Load() != 1 {
			t.Fatal("expected a single authenticated request and refused redirect")
		}
	})
	t.Run("concurrent", func(t *testing.T) {
		const n = 32
		var wg sync.WaitGroup
		for i := range n {
			wg.Go(func() {
				k := "parallel-" + strconv.Itoa(i)
				if err := propose(k); err != nil {
					t.Error(err)
					return
				}
				if v, _ := store.get(k); v != "forwarded" {
					t.Error("missing concurrent write")
				}
			})
		}
		wg.Wait()
	})
	t.Run("rotation", func(t *testing.T) {
		clock.Add(int64(21 * time.Hour / time.Second))
		if err := propose("renewed"); err != nil {
			t.Fatal(err)
		}
		fresh := testLeaf(t, follower.identity)
		if bytes.Equal(good.Leaf.Raw, fresh.Leaf.Raw) || bytes.Equal(oldLeader.Leaf.Raw, testLeaf(t, leader.identity).Leaf.Raw) {
			t.Fatal("leaf did not rotate")
		}
		clock.Add(int64(4 * time.Hour / time.Second))
		r := request(t, "stale", "follower", now())
		if code := send(t, r, good, false); code != 0 {
			t.Fatalf("expired client reached HTTP %d", code)
		}
		if code := send(t, r, fresh, false); code != 200 {
			t.Fatalf("renewed control returned %d", code)
		}
	})
	if err := follower.Shutdown(); err != nil {
		t.Fatal(err)
	}
	if err := leader.Shutdown(); err != nil {
		t.Fatal(err)
	}
	if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		_ = c.Close()
		t.Error("listener still reachable")
	}
	checkSensitive(t, logs.Bytes(), sensitive...)
}

func randBytes() []byte {
	b := make([]byte, 16)
	rand.Read(b)
	return b
}

func TestForwardNonceWindow(t *testing.T) {
	var replay nonceCache
	var wins atomic.Int32
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			if replay.accept("same", 100, 100) {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatal("nonce must be consumed exactly once")
	}
	var c nonceCache
	if !c.accept("first", 160, 100) || c.accept("first", 160, 220) || c.accept("first", 160, 221) {
		t.Fatal("replay at or beyond future skew boundary")
	}
	if !c.accept("first", 221, 221) {
		t.Fatal("expired entry not reclaimed")
	}
	for i := 1; i < maxNonces; i++ {
		if !c.accept(strconv.Itoa(i), 221, 221) {
			t.Fatal("early eviction")
		}
	}
	if c.accept("overflow", 221, 221) || c.accept("first", 221, 221) {
		t.Fatal("cache failed open")
	}
	if !c.accept("overflow", 282, 282) || len(c.until) != 1 {
		t.Fatal("cache did not reclaim space")
	}
}

func TestForwardRedirect(t *testing.T) {
	var followed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != ApplyPath {
			followed.Store(true)
			return
		}
		http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	f := HTTPForwarder(randBytes(), func(string) string { return srv.Listener.Addr().String() }, nil)
	if _, err := f(context.Background(), "leader", []byte("{}")); err == nil || followed.Load() {
		t.Fatal("redirect accepted")
	}
}

func TestForwardConfig(t *testing.T) {
	node, _ := NewNodeConfig("s05.test", "127.0.0.1", freeUDPPort(t))
	for _, cfg := range []Config{
		{Node: node, ForwardTransport: "typo"},
		{Node: node, ForwardTransport: ForwardMTLS},
		{Node: node, ForwardTransport: ForwardMTLS, SecretKey: randBytes(), ForwardPort: 65536},
	} {
		if m, err := NewManager(cfg); err == nil {
			_ = m.Shutdown()
			t.Fatal("invalid configuration accepted")
		}
	}
	m, err := NewManager(Config{Node: node, RaftPort: testPort(t), SecretKey: randBytes(), Logger: discardLogger()})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Shutdown() }()
	if m.cfg.ForwardTransport != ForwardHTTP || m.identity != nil || m.ApplyHandler() == nil {
		t.Fatal("wrong default forwarding mode")
	}
}
