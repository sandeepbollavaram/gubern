//go:build integration

package integration

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/testutil"
)

// Remote access (R2): plain HTTP only on loopback, a TLS listener for other
// devices, and pairing links that carry the TLS address and the fingerprint
// the phone pins. The pinned client below checks the server the way the
// phone app does (mobile/lib/src/pinning.dart): no system roots, exactly one
// certificate accepted, by its SHA-256.

func pinnedClient(fp string) *http.Client {
	return &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{
			InsecureSkipVerify: true, // replaced by the pin check below
			VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
				if len(raw) == 0 {
					return errors.New("no certificate")
				}
				sum := sha256.Sum256(raw[0])
				if hex.EncodeToString(sum[:]) != fp {
					return errors.New("certificate does not match the pinned fingerprint")
				}
				return nil
			},
		}},
	}
}

type statusBody struct {
	Machine struct {
		Name string `json:"name"`
		TLS  *struct {
			Listen      string `json:"listen"`
			Fingerprint string `json:"fingerprint"`
		} `json:"tls"`
	} `json:"machine"`
}

func machineStatus(t *testing.T, p *testutil.VortexProcess, key string) statusBody {
	t.Helper()
	code, body := apiCall(t, p, http.MethodGet, "/api/status", key, nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/status = %d: %s", code, body)
	}
	var st statusBody
	if err := json.Unmarshal(body, &st); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestRemoteAccess_TLSListenerPinningAndPairing(t *testing.T) {
	key := seedAdminKey(t)
	tlsAddr := "127.0.0.1:" + itoa(testutil.FreePort(t))
	t.Setenv("GUBERN_API_TLS_LISTEN", tlsAddr)

	bin := getNetBinary(t)
	cfg := testutil.WriteTestConfig(t, netConfig(""))
	p := testutil.StartVortex(t, bin, cfg)

	st := machineStatus(t, p, key)
	if st.Machine.Name == "" || st.Machine.TLS == nil || len(st.Machine.TLS.Fingerprint) != 64 {
		t.Fatalf("status should name the machine and its TLS fingerprint: %+v", st.Machine)
	}
	fp := st.Machine.TLS.Fingerprint
	base := "https://" + tlsAddr

	// The pinned client reaches the API over TLS; the same key works there.
	resp, err := pinnedClient(fp).Get(base + "/health")
	if err != nil {
		t.Fatalf("pinned TLS request failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /health over TLS = %d", resp.StatusCode)
	}

	// A different certificate is refused: a client pinned to another
	// fingerprint can't complete the handshake.
	wrong := strings.Repeat("0", 64)
	if resp, err := pinnedClient(wrong).Get(base + "/health"); err == nil {
		_ = resp.Body.Close()
		t.Fatal("a client pinned to another certificate was accepted")
	}

	// A pairing link made through the TLS listener names that listener and
	// carries the fingerprint. The Host is how the phone's network sees it.
	req, _ := http.NewRequest(http.MethodPost, base+"/api/pairing", bytes.NewReader([]byte(`{"purpose":"device","label":"r2"}`)))
	req.Host = "192.0.2.10:" + portOf(tlsAddr)
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err = pinnedClient(fp).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var pairing struct {
		QR          string `json:"qr"`
		ServerURL   string `json:"server_url"`
		Fingerprint string `json:"fingerprint"`
		Warning     string `json:"warning"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&pairing)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /api/pairing over TLS = %d", resp.StatusCode)
	}
	link, err := url.Parse(pairing.QR)
	if err != nil {
		t.Fatal(err)
	}
	q := link.Query()
	if q.Get("u") != "https://192.0.2.10:"+portOf(tlsAddr) || q.Get("fp") != fp || pairing.Warning != "" {
		t.Fatalf("pairing link should name the TLS listener and its fingerprint: u=%q fp=%q warning=%q", q.Get("u"), q.Get("fp"), pairing.Warning)
	}

	// The fingerprint survives a restart, so paired phones keep working.
	p.Stop(t)
	p2 := p.Restart(t)
	if got := machineStatus(t, p2, key).Machine.TLS; got == nil || got.Fingerprint != fp {
		t.Fatalf("fingerprint changed across a restart: %s → %+v", fp, got)
	}
}

func TestRemoteAccess_WithoutTLSPairingSaysWhy(t *testing.T) {
	key := seedAdminKey(t)
	t.Setenv("GUBERN_API_TLS_LISTEN", "")
	bin := getNetBinary(t)
	p := testutil.StartVortex(t, bin, testutil.WriteTestConfig(t, netConfig("")))
	defer p.Stop(t)

	if st := machineStatus(t, p, key); st.Machine.TLS != nil {
		t.Fatalf("no TLS listener was configured, status reports one: %+v", st.Machine.TLS)
	}
	code, body := apiCall(t, p, http.MethodPost, "/api/pairing", key, map[string]string{"purpose": "device"})
	if code != http.StatusCreated {
		t.Fatalf("POST /api/pairing = %d: %s", code, body)
	}
	var pairing struct {
		Warning string `json:"warning"`
		QR      string `json:"qr"`
	}
	_ = json.Unmarshal(body, &pairing)
	if !strings.Contains(pairing.Warning, "GUBERN_API_TLS_LISTEN") || strings.Contains(pairing.QR, "fp=") {
		t.Fatalf("without TLS the response must say how to enable it and carry no fingerprint: %+v", pairing)
	}
}

// The plain listener can't be shadowed: while the server runs, another
// process can't bind its loopback address.
func TestRemoteAccess_PlainListenerCannotBeShadowed(t *testing.T) {
	bin := getNetBinary(t)
	p := testutil.StartVortex(t, bin, testutil.WriteTestConfig(t, netConfig("")))
	defer p.Stop(t)
	u, _ := url.Parse(p.APIAddr)
	if ln, err := net.Listen("tcp", u.Host); err == nil {
		_ = ln.Close()
		t.Fatalf("another process bound %s while the server held it", u.Host)
	}
}

func portOf(addr string) string {
	_, p, _ := net.SplitHostPort(addr)
	return p
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
