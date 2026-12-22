package update

import (
	"crypto/ed25519"
	"errors"
)

// ErrNoPinnedKey is returned when a local release bundle is checked but no
// release-signing key is pinned: without the trust anchor an executable
// upgrade is refused, never installed on integrity alone.
var ErrNoPinnedKey = errors.New("update: no release-signing key is pinned, so the release can't be authenticated")

// VerifyLocalChecksums checks a local bundle's checksums.txt bytes against
// its detached signature with pubKeyB64 (the pinned ReleaseSigningPublicKey
// in production; a test key in tests) and returns the parsed name→SHA-256
// map from exactly those verified bytes.
func VerifyLocalChecksums(pubKeyB64 string, sums, sig []byte) (map[string]string, error) {
	if pubKeyB64 == "" {
		return nil, ErrNoPinnedKey
	}
	pub, err := decodeSigningKey(pubKeyB64)
	if err != nil {
		return nil, err
	}
	raw, err := decodeSignature(sig)
	if err != nil {
		return nil, err
	}
	if !ed25519.Verify(pub, sums, raw) {
		return nil, ErrBadSignature
	}
	return ParseChecksums(string(sums)), nil
}
