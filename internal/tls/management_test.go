package vtls

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"testing"
)

func newMgmtStore(t *testing.T) (*Store, *LocalCA) {
	t.Helper()
	store, err := NewStore(filepath.Join(t.TempDir(), "mgmt"), []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	ca, err := NewLocalCA(store)
	if err != nil {
		t.Fatal(err)
	}
	return store, ca
}

func TestManagementCert_StableAcrossRestartsAndAddressChanges(t *testing.T) {
	store, ca := newMgmtStore(t)
	first, err := LoadOrIssueManagementCert(store, ca, []string{"laptop", "192.168.1.20"})
	if err != nil {
		t.Fatal(err)
	}
	if !first.Reissued {
		t.Fatal("the first call should issue a certificate")
	}
	// A later start, after the machine got a different address, keeps the
	// same certificate: devices pin its fingerprint.
	again, err := LoadOrIssueManagementCert(store, ca, []string{"laptop", "10.0.0.7"})
	if err != nil {
		t.Fatal(err)
	}
	if again.Reissued || again.Fingerprint != first.Fingerprint {
		t.Fatalf("certificate changed between starts: %s → %s (reissued %t)", first.Fingerprint, again.Fingerprint, again.Reissued)
	}
}

func TestManagementCert_FingerprintIsSHA256OfLeafDER(t *testing.T) {
	store, ca := newMgmtStore(t)
	mc, err := LoadOrIssueManagementCert(store, ca, nil)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(mc.Cert.Certificate[0])
	if mc.Fingerprint != hex.EncodeToString(sum[:]) || len(mc.Fingerprint) != 64 {
		t.Fatalf("fingerprint %q is not the leaf's SHA-256", mc.Fingerprint)
	}
}

func TestManagementCert_CoversLoopbackAndGivenNames(t *testing.T) {
	store, ca := newMgmtStore(t)
	mc, err := LoadOrIssueManagementCert(store, ca, []string{"laptop", "192.168.1.20"})
	if err != nil {
		t.Fatal(err)
	}
	leaf := mc.Cert.Leaf
	for _, host := range []string{"localhost", "laptop", "127.0.0.1", "192.168.1.20"} {
		if err := leaf.VerifyHostname(host); err != nil {
			t.Errorf("certificate doesn't cover %s: %v", host, err)
		}
	}
	if mc.NotAfter.Sub(leaf.NotBefore) < 365*24*3600e9 {
		t.Errorf("management cert should be long-lived (pinned), got %s", mc.NotAfter.Sub(leaf.NotBefore))
	}
}

// The phone app pins the certificate Dart's badCertificateCallback receives,
// which is the top of the presented chain. So the listener must present the
// leaf alone; with the CA attached the phone saw the CA and pairing always
// failed (real-device finding, R2).
func TestManagementCert_ServesTheLeafAlone(t *testing.T) {
	store, ca := newMgmtStore(t)
	mc, err := LoadOrIssueManagementCert(store, ca, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(mc.Cert.Certificate) != 1 {
		t.Fatalf("chain has %d certificates; serve the pinned leaf alone", len(mc.Cert.Certificate))
	}
	again, err := LoadOrIssueManagementCert(store, ca, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Cert.Certificate) != 1 || again.Fingerprint != mc.Fingerprint {
		t.Fatal("a stored certificate must also be served as the leaf alone, same fingerprint")
	}
}
