package vtls

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"time"
)

// The management API's TLS certificate (remote access, design G1). Paired
// devices pin its SHA-256, so it is long-lived and kept stable: it is
// reissued only when it nears expiry (or is missing), never because the
// machine's addresses changed. A pin is checked against the certificate, not
// the hostname, so a new DHCP address doesn't break pairing. A reissue means
// re-pairing devices (decision D-RA1).
const (
	managementCertDomain = "_management-api"
	managementValidity   = 2 * 365 * 24 * time.Hour
	managementRenewAt    = 30 * 24 * time.Hour
)

// ManagementCert is the management API's server certificate and the
// fingerprint devices pin.
type ManagementCert struct {
	Cert        *tls.Certificate
	Fingerprint string // lowercase hex SHA-256 of the leaf's DER
	NotAfter    time.Time
	Reissued    bool // true when this call created a new certificate
}

// LoadOrIssueManagementCert returns the stored management certificate, or
// signs a new one with ca when none is stored or it expires within 30 days.
// names are extra DNS names and IPs (the machine's hostname and addresses at
// issue time) added to localhost, 127.0.0.1 and ::1.
func LoadOrIssueManagementCert(store *Store, ca *LocalCA, names []string) (*ManagementCert, error) {
	if store == nil || ca == nil {
		return nil, errors.New("vtls: management cert needs a store and a CA")
	}
	if need, err := store.NeedsRenewal(managementCertDomain, managementRenewAt); err == nil && !need {
		if cert, lerr := store.Load(managementCertDomain); lerr == nil {
			return describe(cert, false)
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("vtls: checking management cert: %w", err)
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("vtls: generating management key: %w", err)
	}
	serial, err := randSerial()
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "Gubern management API", Organization: []string{"Gubern"}},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(managementValidity),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")},
	}
	for _, n := range names {
		if n == "" {
			continue
		}
		if ip := net.ParseIP(n); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, n)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.caCert, &key.PublicKey, ca.caKey)
	if err != nil {
		return nil, fmt.Errorf("vtls: signing management cert: %w", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	// The leaf alone, no CA in the chain: devices pin the exact certificate,
	// and Dart's badCertificateCallback (the phone app) is handed the top of
	// an untrusted chain. With the CA attached it saw the CA, so the leaf's
	// fingerprint never matched (found on a real OnePlus Nord CE4, R2).
	cert := &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
	if err := store.Save(managementCertDomain, cert); err != nil {
		return nil, fmt.Errorf("vtls: saving management cert: %w", err)
	}
	return describe(cert, true)
}

func describe(cert *tls.Certificate, reissued bool) (*ManagementCert, error) {
	if len(cert.Certificate) == 0 {
		return nil, errors.New("vtls: management cert has no certificate")
	}
	// Serve the leaf only, also for a certificate stored with its CA by an
	// earlier build (see LoadOrIssueManagementCert).
	cert.Certificate = cert.Certificate[:1]
	leaf := cert.Leaf
	if leaf == nil {
		var err error
		if leaf, err = x509.ParseCertificate(cert.Certificate[0]); err != nil {
			return nil, err
		}
		cert.Leaf = leaf
	}
	return &ManagementCert{
		Cert:        cert,
		Fingerprint: Fingerprint(cert.Certificate[0]),
		NotAfter:    leaf.NotAfter,
		Reissued:    reissued,
	}, nil
}

// Fingerprint is the lowercase hex SHA-256 of a certificate's DER bytes, the
// form the phone app pins (mobile/lib/src/pinning.dart).
func Fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:])
}
