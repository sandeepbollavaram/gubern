// Package presence is user verification at this computer: a WebAuthn
// assertion from a platform authenticator (Windows Hello on Windows), with
// user verification required, checked by the server and bound to exactly
// one privileged operation.
//
// It exists because the earlier "at the PC" step-up re-presented the API key
// (third review A1): a script holding the owner's key could pass it. A
// WebAuthn assertion with the UV flag needs the authenticator's own user
// verification (face, fingerprint or PIN), which a script holding the key
// doesn't have.
//
// What the server can and can't prove, stated plainly:
//   - verified by the server: the signature with the enrolled public key over
//     this server's challenge, the exact origin and RP ID, the UP and UV
//     flags, the sign counter, the credential's owner and revocation;
//   - requested, not proven: that the authenticator is a platform one and
//     that its user verification was biometric or a PIN. Attestation is
//     "none", so the hardware isn't attested; a software authenticator that
//     sets UV (a browser's virtual authenticator, driven by a local program
//     with debugging access) can't be told apart. Enrollment therefore needs
//     a one-time code from the local CLI as well as the ceremony.
//
// The ceremony runs on its own listener (listener.go): 127.0.0.1 only, origin
// http://localhost:<port>, RP ID "localhost", no API keys, no cookies read, no
// relayed requests, strict CSP. The main API creates a request for an
// operation; the person confirms it on that page; the main API consumes the
// verified request once, for that operation's hash only.
package presence

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Operation is the exact privileged action a person confirms. Every field
// is shown on the confirmation page and covered by Hash: a request confirmed
// for one operation never authorizes another.
type Operation struct {
	// Kind names the operation, e.g. "audit_key_rotate".
	Kind string `json:"kind"`
	// Target is what it acts on, e.g. "audit log".
	Target string `json:"target"`
	// Summary is one line describing the change.
	Summary string `json:"summary"`
	// Params are the operation's exact inputs, shown verbatim.
	Params map[string]string `json:"params,omitempty"`
	// Reason is why, as the person gave it.
	Reason string `json:"reason"`
	// Owner is the principal that asked; only that principal's credentials
	// can confirm it.
	Owner string `json:"owner"`
}

// ErrBadOperation is returned for an operation that can't be shown safely.
var ErrBadOperation = errors.New("presence: the operation can't be shown safely")

var kindRE = regexp.MustCompile(`^[a-z][a-z0-9_.]{0,63}$`)

// Validate checks every field is present where required, bounded, and free of
// characters that could hide or reorder what the person reads (control
// characters, bidirectional overrides).
func (o Operation) Validate() error {
	if !kindRE.MatchString(o.Kind) {
		return fmt.Errorf("%w: kind %q", ErrBadOperation, o.Kind)
	}
	if o.Owner == "" {
		return fmt.Errorf("%w: no owner", ErrBadOperation)
	}
	if strings.TrimSpace(o.Reason) == "" {
		return fmt.Errorf("%w: no reason", ErrBadOperation)
	}
	for name, v := range map[string]struct {
		s        string
		min, max int
	}{
		"target":  {o.Target, 1, 256},
		"summary": {o.Summary, 1, 200},
		"reason":  {o.Reason, 1, 500},
		"owner":   {o.Owner, 1, 128},
	} {
		if err := displayable(v.s, v.min, v.max); err != nil {
			return fmt.Errorf("%w: %s %v", ErrBadOperation, name, err)
		}
	}
	if len(o.Params) > 16 {
		return fmt.Errorf("%w: too many parameters", ErrBadOperation)
	}
	for k, v := range o.Params {
		if err := displayable(k, 1, 64); err != nil {
			return fmt.Errorf("%w: parameter name %v", ErrBadOperation, err)
		}
		if err := displayable(v, 0, 512); err != nil {
			return fmt.Errorf("%w: parameter %s %v", ErrBadOperation, k, err)
		}
	}
	return nil
}

func displayable(s string, minLen, maxLen int) error {
	if !utf8.ValidString(s) {
		return errors.New("isn't valid UTF-8")
	}
	n := utf8.RuneCountInString(s)
	if n < minLen || n > maxLen {
		return fmt.Errorf("must be %d to %d characters", minLen, maxLen)
	}
	for _, r := range s {
		switch {
		case unicode.IsControl(r):
			return errors.New("contains a control character")
		case unicode.Is(unicode.Cf, r):
			// Invisible format characters (zero-width space and joiners,
			// word joiner, BOM, soft hyphen) can hide what is read (review
			// finding 6); bidi overrides are Cf too.
			return errors.New("contains an invisible formatting character")
		case r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069, r == 0x200E, r == 0x200F, r == 0x061C:
			return errors.New("contains a bidirectional override")
		}
	}
	return nil
}

// hashDomain separates operation hashes from every other hash Gubern makes.
const hashDomain = "gubern.presence.operation.v1"

// Hash is the canonical action hash: SHA-256 over a fixed-order JSON form
// with the parameters sorted by name, under a domain prefix.
func (o Operation) Hash() string {
	keys := make([]string, 0, len(o.Params))
	for k := range o.Params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	params := make([][2]string, 0, len(keys))
	for _, k := range keys {
		params = append(params, [2]string{k, o.Params[k]})
	}
	canon := struct {
		Domain  string      `json:"d"`
		Kind    string      `json:"k"`
		Target  string      `json:"t"`
		Summary string      `json:"s"`
		Params  [][2]string `json:"p"`
		Reason  string      `json:"r"`
		Owner   string      `json:"o"`
	}{hashDomain, o.Kind, o.Target, o.Summary, params, o.Reason, o.Owner}
	b, _ := json.Marshal(canon)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
