// Package presencetest is a software WebAuthn authenticator for tests: an
// ES256 key and "none" attestation, built byte by byte (CBOR included) so
// every field a server checks can be bent. It is not Windows Hello and proves
// nothing about it. Only tests import it.
package presencetest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"testing"

	"github.com/go-webauthn/webauthn/protocol"
)

// Authenticator-data flags.
const (
	FlagUP = 0x01
	FlagUV = 0x04
	FlagBE = 0x08
	FlagBS = 0x10
	FlagAT = 0x40
)

// Authenticator is one software credential.
type Authenticator struct {
	key    *ecdsa.PrivateKey
	credID []byte
	count  uint32
	aaguid [16]byte
}

// New makes an authenticator with a fresh key and credential ID.
func New(t testing.TB) *Authenticator {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := make([]byte, 32)
	_, _ = rand.Read(id)
	a := &Authenticator{key: k, credID: id}
	_, _ = rand.Read(a.aaguid[:])
	return a
}

// Minimal CBOR (RFC 8949) for what attestation needs.
func cborHead(major byte, n uint64) []byte {
	switch {
	case n < 24:
		return []byte{major<<5 | byte(n)}
	case n < 256:
		return []byte{major<<5 | 24, byte(n)}
	case n < 65536:
		return []byte{major<<5 | 25, byte(n >> 8), byte(n)}
	}
	b := []byte{major<<5 | 26, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(b[1:], uint32(n))
	return b
}
func cborInt(v int) []byte {
	if v >= 0 {
		return cborHead(0, uint64(v))
	}
	return cborHead(1, uint64(-1-v))
}
func cborBytes(b []byte) []byte { return append(cborHead(2, uint64(len(b))), b...) }
func cborText(s string) []byte  { return append(cborHead(3, uint64(len(s))), s...) }
func cborMap(pairs int) []byte  { return cborHead(5, uint64(pairs)) }
func cat(parts ...[]byte) []byte {
	var o []byte
	for _, p := range parts {
		o = append(o, p...)
	}
	return o
}

func (a *Authenticator) coseKey() []byte {
	x := a.key.X.FillBytes(make([]byte, 32))
	y := a.key.Y.FillBytes(make([]byte, 32))
	return cat(cborMap(5),
		cborInt(1), cborInt(2), // kty: EC2
		cborInt(3), cborInt(-7), // alg: ES256
		cborInt(-1), cborInt(1), // crv: P-256
		cborInt(-2), cborBytes(x),
		cborInt(-3), cborBytes(y))
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// Bend changes what the authenticator sends; zero fields mean the honest
// value.
type Bend struct {
	Origin    string // default: the service's origin
	RPID      string // default: localhost
	Type      string // default: webauthn.get / webauthn.create
	Flags     byte   // 0 → UP|UV
	Challenge []byte // default: the one in the options
	Attach    string // default: platform
}

func (a *Authenticator) clientData(typ string, challenge []byte, origin string) []byte {
	b, _ := json.Marshal(map[string]any{"type": typ, "challenge": b64(challenge), "origin": origin, "crossOrigin": false})
	return b
}

func (a *Authenticator) authData(rpID string, flags byte, attested bool) []byte {
	h := sha256.Sum256([]byte(rpID))
	a.count++
	cnt := make([]byte, 4)
	binary.BigEndian.PutUint32(cnt, a.count)
	ad := cat(h[:], []byte{flags}, cnt)
	if attested {
		l := make([]byte, 2)
		binary.BigEndian.PutUint16(l, uint16(len(a.credID)))
		ad = cat(ad, a.aaguid[:], l, a.credID, a.coseKey())
	}
	return ad
}

func (b Bend) fill(origin string, typ string, ch []byte) Bend {
	if b.Origin == "" {
		b.Origin = origin
	}
	if b.RPID == "" {
		b.RPID = "localhost"
	}
	if b.Type == "" {
		b.Type = typ
	}
	if b.Flags == 0 {
		b.Flags = FlagUP | FlagUV
	}
	if b.Challenge == nil {
		b.Challenge = ch
	}
	if b.Attach == "" {
		b.Attach = "platform"
	}
	return b
}

// Create answers a registration ceremony.
func (a *Authenticator) Create(origin string, opts *protocol.CredentialCreation, bd Bend) []byte {
	bd = bd.fill(origin, "webauthn.create", opts.Response.Challenge)
	cd := a.clientData(bd.Type, bd.Challenge, bd.Origin)
	ad := a.authData(bd.RPID, bd.Flags|FlagAT, true)
	att := cat(cborMap(3), cborText("fmt"), cborText("none"), cborText("attStmt"), cborMap(0), cborText("authData"), cborBytes(ad))
	out, _ := json.Marshal(map[string]any{
		"id": b64(a.credID), "rawId": b64(a.credID), "type": "public-key",
		"authenticatorAttachment": bd.Attach,
		"clientExtensionResults":  map[string]any{},
		"response": map[string]any{
			"clientDataJSON": b64(cd), "attestationObject": b64(att), "transports": []string{"internal"},
		},
	})
	return out
}

// Get answers an assertion ceremony.
func (a *Authenticator) Get(origin string, opts *protocol.CredentialAssertion, bd Bend) []byte {
	bd = bd.fill(origin, "webauthn.get", opts.Response.Challenge)
	cd := a.clientData(bd.Type, bd.Challenge, bd.Origin)
	ad := a.authData(bd.RPID, bd.Flags, false)
	sum := sha256.Sum256(cd)
	digest := sha256.Sum256(append(append([]byte{}, ad...), sum[:]...)) // ES256: ECDSA over SHA-256
	sig, err := ecdsa.SignASN1(rand.Reader, a.key, digest[:])
	if err != nil {
		panic(err)
	}
	out, _ := json.Marshal(map[string]any{
		"id": b64(a.credID), "rawId": b64(a.credID), "type": "public-key",
		"authenticatorAttachment": bd.Attach,
		"clientExtensionResults":  map[string]any{},
		"response": map[string]any{
			"clientDataJSON": b64(cd), "authenticatorData": b64(ad), "signature": b64(sig),
		},
	})
	return out
}
