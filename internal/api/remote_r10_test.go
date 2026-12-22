package api

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/authz"
)

func selfSigned(t *testing.T) tls.Certificate {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// R10: several TLS listeners (a LAN and a VPN address) serve the same API
// with one certificate.
func TestListenTLS_SeveralAddresses(t *testing.T) {
	f := newAuthzFixture(t)
	if err := f.s.ListenTLS([]string{"127.0.0.1:0", "127.0.0.1:0"}, selfSigned(t), "ab", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	f.s.Start()
	t.Cleanup(func() { _ = f.s.Shutdown(t.Context()) })
	listens := f.s.Machine().TLS.Listens
	if len(listens) != 2 || listens[0] == listens[1] {
		t.Fatalf("listens = %v", listens)
	}
	c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // test cert
	for _, l := range listens {
		res, err := c.Get("https://" + l + "/health")
		if err != nil {
			t.Fatalf("%s: %v", l, err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s: %d", l, res.StatusCode)
		}
	}
	if err := (&Server{}).ListenTLS(nil, selfSigned(t), "x", time.Now()); err == nil {
		t.Fatal("no addresses accepted")
	}
}

func TestReachableURLs_OrderAndCoverage(t *testing.T) {
	t.Setenv("GUBERN_PUBLIC_URL", "https://pc.tail1234.ts.net:9443, https://pc.example.net/")
	s := &Server{mgmtTLS: &ManagementTLS{Listens: []string{"0.0.0.0:9443"}, Fingerprint: "ab"}}
	got := s.reachableURLs("https://192.168.1.20:9443")
	if len(got) < 3 || got[0] != "https://192.168.1.20:9443" || got[1] != "https://pc.tail1234.ts.net:9443" || got[2] != "https://pc.example.net" {
		t.Fatalf("urls = %v", got)
	}
	seen := map[string]bool{}
	for _, u := range got {
		if seen[u] {
			t.Fatalf("duplicate %s in %v", u, got)
		}
		seen[u] = true
	}
	bound := &Server{mgmtTLS: &ManagementTLS{Listens: []string{"10.0.0.5:9443", "100.101.102.103:9443"}}}
	if !bound.tlsCovers("10.0.0.5") || !bound.tlsCovers("100.101.102.103") || bound.tlsCovers("10.0.0.6") {
		t.Fatal("coverage of specific listeners is wrong")
	}
	// Each address gets the port of the listener that covers it.
	mixed := &Server{mgmtTLS: &ManagementTLS{Listens: []string{"0.0.0.0:9443", "100.101.102.103:9444"}}}
	if mixed.tlsPortFor("100.101.102.103") != "9444" || mixed.tlsPortFor("192.168.1.9") != "9443" {
		t.Fatalf("ports: %q %q", mixed.tlsPortFor("100.101.102.103"), mixed.tlsPortFor("192.168.1.9"))
	}
	old := &Server{mgmtTLS: &ManagementTLS{Listen: "[::]:9443"}}
	if !old.tlsCovers("192.168.1.9") {
		t.Fatal("a wildcard Listen without Listens must cover every address")
	}
	if !tailnet.Contains([]byte{100, 101, 102, 103}) || tailnet.Contains([]byte{100, 128, 0, 1}) {
		t.Fatal("tailnet range")
	}
}

// The pairing link carries the alternates (a=), all under the one pin.
func TestPairingLink_CarriesAlternates(t *testing.T) {
	t.Setenv("GUBERN_PUBLIC_URL", "https://192.168.1.20:9443,https://pc.tail1234.ts.net:9443")
	f := newAuthzFixture(t)
	f.s.mgmtTLS = &ManagementTLS{Listen: "0.0.0.0:9443", Listens: []string{"0.0.0.0:9443"}, Fingerprint: strings.Repeat("ab", 32)}
	_, key := f.principal(t, authz.Person, "owner")
	rec := f.do(http.MethodPost, "/api/pairing", key, `{"purpose":"device","label":"phone"}`)
	var out struct {
		QR         string   `json:"qr"`
		Alternates []string `json:"alternates"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	u, err := url.Parse(out.QR)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("u") != "https://192.168.1.20:9443" || q.Get("fp") == "" {
		t.Fatalf("link = %s", out.QR)
	}
	alts := q["a"]
	if len(alts) == 0 || alts[0] != "https://pc.tail1234.ts.net:9443" || len(out.Alternates) != len(alts) {
		t.Fatalf("alternates = %v (body %v)", alts, out.Alternates)
	}
	for _, a := range alts {
		if a == q.Get("u") || !strings.HasPrefix(a, "https://") {
			t.Fatalf("bad alternate %q", a)
		}
	}
}

// Webhooks and the pairing base use only the first GUBERN_PUBLIC_URL entry.
func TestPublicURL_FirstEntryOnly(t *testing.T) {
	t.Setenv("GUBERN_PUBLIC_URL", " https://gubern.example.com/ , https://pc.tail1234.ts.net:9443")
	if got := PublicURL(); got != "https://gubern.example.com" {
		t.Fatalf("PublicURL = %q", got)
	}
	t.Setenv("GUBERN_PUBLIC_URL", "")
	if PublicURL() != "" {
		t.Fatal("unset should be empty")
	}
}
