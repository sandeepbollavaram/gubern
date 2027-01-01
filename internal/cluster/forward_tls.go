package cluster

import (
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	forwardCAInfo = "gubern cluster ca v1"
	// A fixed service name keeps normal DNS and chain verification enabled.
	// The SPIFFE URI below identifies the actual node, independent of its IP.
	forwardDNS   = "forward.cluster.invalid"
	leafLifetime = 24 * time.Hour
	renewBefore  = 4 * time.Hour
	// leafBackdate lets members whose clocks differ still know each other:
	// renewBefore covers one that is ahead, this one that is behind. How old
	// a forwarded write may be is a separate, far tighter check (maxSkew).
	leafBackdate = 4 * time.Hour
)

var (
	domainName  = regexp.MustCompile(`^[a-z0-9._-]{1,255}$`)
	nodeName    = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,255}$`)
	errPeer     = errors.New("cluster: untrusted forwarding peer")
	errIdentity = errors.New("cluster: cannot issue forwarding identity")
)

// forwardingTLS is independent of the proxy PKI. Only the signing seed is
// reproducible. Each leaf has a fresh key, even after a restart.
type forwardingTLS struct {
	domain, id string
	now        func() time.Time
	member     func(string) bool
	ca         *x509.Certificate
	key        ed25519.PrivateKey
	roots      *x509.CertPool

	mu   sync.Mutex
	leaf *tls.Certificate
}

func validNode(id string) bool {
	return nodeName.MatchString(id) && id != "." && id != ".."
}

func newForwardingTLS(secret []byte, domain, id string, now func() time.Time, member func(string) bool) (*forwardingTLS, error) {
	if n := len(secret); n != 16 && n != 24 && n != 32 {
		return nil, errors.New("cluster: mTLS requires a cluster secret of 16, 24 or 32 bytes")
	}
	if !domainName.MatchString(domain) || !validNode(id) {
		return nil, errors.New("cluster: invalid forwarding trust domain or node ID")
	}
	seed, err := hkdf.Key(sha256.New, secret, nil, forwardCAInfo, ed25519.SeedSize)
	if err != nil {
		return nil, errIdentity
	}
	key := ed25519.NewKeyFromSeed(seed)
	clear(seed)
	// Fixed fields give every member exactly the same self-signed root.
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: forwardCAInfo},
		NotBefore: time.Unix(0, 0), NotAfter: time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC),
		IsCA: true, BasicConstraintsValid: true, MaxPathLenZero: true,
		KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		return nil, errIdentity
	}
	ca, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, errIdentity
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	f := &forwardingTLS{domain: domain, id: id, now: now, member: member, ca: ca, key: key, roots: roots}
	if _, err := f.certificate(); err != nil {
		return nil, err
	}
	return f, nil
}

// Renew on either side of a handshake, without a timer or a gap in verification.
func (f *forwardingTLS) certificate() (*tls.Certificate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	if f.leaf != nil && !now.Before(f.leaf.Leaf.NotBefore) && now.Add(renewBefore).Before(f.leaf.Leaf.NotAfter) {
		return f.leaf, nil
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, errIdentity
	}
	tmpl := &x509.Certificate{
		NotBefore: now.Add(-leafBackdate), NotAfter: now.Add(leafLifetime),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
		DNSNames:    []string{forwardDNS},
		URIs:        []*url.URL{{Scheme: "spiffe", Host: f.domain, Path: "/node/" + f.id}},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, f.ca, pub, f.key)
	if err != nil {
		return nil, errIdentity
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, errIdentity
	}
	f.leaf = &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
	return f.leaf, nil
}

// Check the entire URI. Escaped paths, userinfo, ports and additional
// identities must never be interpreted as a different gossip name.
func (f *forwardingTLS) peer(cs tls.ConnectionState, want string) (string, error) {
	id, err := f.identityOf(cs)
	if err != nil || (want != "" && id != want) || !f.member(id) {
		return "", errPeer
	}
	return id, nil
}

// identityOf is the node a verified certificate of this cluster names.
func (f *forwardingTLS) identityOf(cs tls.ConnectionState) (string, error) {
	if len(cs.VerifiedChains) == 0 || len(cs.VerifiedChains[0]) != 2 {
		return "", errPeer
	}
	cert := cs.VerifiedChains[0][0]
	now := f.now()
	if cert.IsCA || len(cert.URIs) != 1 || now.Before(cert.NotBefore) || !now.Before(cert.NotAfter) {
		return "", errPeer
	}
	id := strings.TrimPrefix(cert.URIs[0].Path, "/node/")
	if !validNode(id) || cert.URIs[0].String() != "spiffe://"+f.domain+"/node/"+id {
		return "", errPeer
	}
	return id, nil
}

func (f *forwardingTLS) config(leader string) *tls.Config {
	cfg := &tls.Config{
		MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13,
		Time: f.now, SessionTicketsDisabled: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			_, err := f.peer(cs, leader)
			return err
		},
	}
	if leader == "" {
		cfg.ClientCAs = f.roots
		cfg.ClientAuth = tls.RequireAndVerifyClientCert
		cfg.GetCertificate = func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return f.certificate() }
	} else {
		cfg.RootCAs = f.roots
		cfg.ServerName = forwardDNS
		cfg.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return f.certificate() }
	}
	return cfg
}
