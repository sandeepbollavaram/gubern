package audit

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Audit-key rotation (continuation mission, owner-approved design).
//
// The audit log has its own signing key. Rotating it never rewrites a
// record: every entry keeps the signature it was written with and names the
// key that made it (KID; "" is the original key). A rotation is itself an
// entry, signed by the OLD key, that hands over to the new one:
//
//	action "audit.key.rotated", detail:
//	  next_kid    the new key's identifier
//	  next_fp     the new key's fingerprint (SHA-256 over a domain tag and
//	              the key), so a substituted key is detected
//	  next_proof  HMAC under the NEW key over the previous hash, the entry's
//	              sequence number and next_kid: proof the new key existed
//	              and was chosen at that point in the chain
//
// Entries after it are signed with the new key (format v3, which covers
// the KID). A verifier needs every historical key (kept in the key file,
// never deleted while records need them), checks each rotation's
// fingerprint and proof, refuses a key change without a rotation entry, a
// missing or substituted key, and any entry signed with a revoked key after
// its revocation.
//
// The original key is not stored: it is derived from the master key as
// before. Until the first rotation nothing changes on disk: entries are
// written exactly as before (v2, no KID).

// RotationAction is the audit action of a key handover.
const RotationAction = "audit.key.rotated"

// Errors.
var (
	ErrMissingKey     = errors.New("audit: a signing key needed to verify the log is missing")
	ErrKeySubstituted = errors.New("audit: a key doesn't match the fingerprint its rotation recorded")
	ErrKeyRevoked     = errors.New("audit: an entry was signed with a revoked key after its revocation")
	ErrBadRotation    = errors.New("audit: invalid key rotation")
)

// KeyInfo is one audit signing key.
type KeyInfo struct {
	ID        string     `json:"kid"`
	Key       []byte     `json:"key"`
	CreatedAt time.Time  `json:"created_at"`
	State     string     `json:"state"` // pending, active, retired
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
}

// Fingerprint is a key's public identifier: SHA-256 over a domain tag and
// the key. It reveals nothing usable about the key.
func Fingerprint(key []byte) string {
	h := sha256.New()
	h.Write([]byte("gubern-audit-key-fingerprint\x1f"))
	h.Write(key)
	return hex.EncodeToString(h.Sum(nil))
}

func rotationProof(newKey []byte, prevHash string, seq uint64, nextKID string) string {
	mac := hmac.New(sha256.New, newKey)
	mac.Write([]byte("gubern-audit-rotation\x1f" + prevHash + "\x1f" + strconv.FormatUint(seq, 10) + "\x1f" + nextKID))
	return hex.EncodeToString(mac.Sum(nil))
}

// rotationNext reports the key a rotation entry hands over to.
func rotationNext(e Entry) (string, bool) {
	if e.Action != RotationAction {
		return "", false
	}
	next, _ := e.Detail["next_kid"].(string)
	return next, next != ""
}

// keyFor returns the key for kid ("" is the original key).
func (l *Log) keyFor(kid string) ([]byte, error) {
	if kid == "" {
		return l.key, nil
	}
	if k, ok := l.keys[kid]; ok && len(k.Key) > 0 {
		return k.Key, nil
	}
	return nil, fmt.Errorf("%w: %q", ErrMissingKey, kid)
}

// checkKeyValidAt refuses an entry signed with a key revoked before it.
func (l *Log) checkKeyValidAt(e Entry) error {
	if e.KID == "" {
		return nil
	}
	k, ok := l.keys[e.KID]
	if !ok {
		return fmt.Errorf("%w: %q", ErrMissingKey, e.KID)
	}
	if k.RevokedAt != nil && e.Timestamp.After(*k.RevokedAt) {
		return fmt.Errorf("%w: %q revoked at %s", ErrKeyRevoked, e.KID, k.RevokedAt.Format(time.RFC3339))
	}
	return nil
}

// checkRotation verifies a rotation entry's handover to next.
func (l *Log) checkRotation(prevHash string, e Entry, next string) error {
	nk, err := l.keyFor(next)
	if err != nil {
		return err
	}
	fp, _ := e.Detail["next_fp"].(string)
	proof, _ := e.Detail["next_proof"].(string)
	if fp == "" || proof == "" || next == e.KID {
		return ErrBadRotation
	}
	if !hmac.Equal([]byte(fp), []byte(Fingerprint(nk))) {
		return fmt.Errorf("%w: %q", ErrKeySubstituted, next)
	}
	if !hmac.Equal([]byte(proof), []byte(rotationProof(nk, prevHash, e.Seq, next))) {
		return fmt.Errorf("%w: %q doesn't prove the handover", ErrKeySubstituted, next)
	}
	return nil
}

// AddKey registers a historical or current signing key for verification
// and signing. The original key ("") can't be replaced this way.
func (l *Log) AddKey(k KeyInfo) error {
	if k.ID == "" || len(k.Key) < 32 {
		return fmt.Errorf("%w: a key needs an identifier and 32 bytes", ErrBadRotation)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.keys == nil {
		l.keys = map[string]KeyInfo{}
	}
	if old, ok := l.keys[k.ID]; ok && !hmac.Equal(old.Key, k.Key) {
		return fmt.Errorf("%w: %q is already registered with a different key", ErrKeySubstituted, k.ID)
	}
	l.keys[k.ID] = k
	return nil
}

// CurrentKID is the key new entries are signed with ("" = original).
func (l *Log) CurrentKID() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.kid
}

// SetCurrentKID sets the signing key for an empty live log (after an
// archival the tail carries no key identifier); the key file holds it.
func (l *Log) SetCurrentKID(kid string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lastSeq != 0 {
		return fmt.Errorf("%w: the log's tail decides its key once it has entries", ErrBadRotation)
	}
	if _, err := l.keyFor(kid); err != nil {
		return err
	}
	l.kid = kid
	return nil
}

// rotate appends the handover entry (signed with the current key) and
// switches signing to next, in one critical section: the proof is made for
// exactly the chain position the entry takes.
func (l *Log) rotate(actor, reason, next string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	nk, err := l.keyFor(next)
	if err != nil {
		return err
	}
	if next == "" || next == l.kid {
		return fmt.Errorf("%w: rotate to a new key", ErrBadRotation)
	}
	seq := l.lastSeq + 1
	detail := map[string]any{
		"from_kid": l.kid, "next_kid": next, "next_fp": Fingerprint(nk),
		"next_proof": rotationProof(nk, l.lastHash, seq, next), "reason": reason,
	}
	if err := l.appendLocked(actor, RotationAction, "audit", detail); err != nil {
		return err
	}
	l.kid = next
	return nil
}

// --- the key file -------------------------------------------------------------

// KeyFile is the durable store of rotated audit keys (0600, in the data
// directory, inside the protected boundary). The original key isn't in it.
type KeyFile struct {
	Current string    `json:"current"`
	Keys    []KeyInfo `json:"keys"`
}

// LoadKeyFile reads the key file (empty when absent).
func LoadKeyFile(path string) (KeyFile, error) {
	var kf KeyFile
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return kf, nil
	}
	if err != nil {
		return kf, fmt.Errorf("audit: reading the key file: %w", err)
	}
	if err := json.Unmarshal(b, &kf); err != nil {
		return kf, fmt.Errorf("audit: the key file is corrupt: %w", err)
	}
	return kf, nil
}

// saveKeyFile writes the key file atomically and durably: a temporary file,
// fsync, rename, then fsync of the directory.
func saveKeyFile(path string, kf KeyFile) error {
	b, err := json.MarshalIndent(kf, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		_ = d.Sync() // best effort: not supported for directories on Windows
		_ = d.Close()
	}
	return nil
}

// OpenKeys loads the key file into the log and finishes or abandons an
// interrupted rotation:
//   - a pending key the log already handed over to becomes active (the
//     rotation entry was written; the key file update was lost);
//   - a pending key the log never mentions is dropped (the rotation entry
//     was never written, so nothing was signed with it);
//   - an empty live log takes the key file's current key.
//
// A key the log needs but the file lacks makes appends fail (fail closed)
// and verification report ErrMissingKey.
func OpenKeys(l *Log, path string) (KeyFile, error) {
	kf, err := LoadKeyFile(path)
	if err != nil {
		return kf, err
	}
	kept := kf.Keys[:0]
	changed := false
	tail := l.CurrentKID()
	for _, k := range kf.Keys {
		if k.State == "pending" {
			if k.ID == tail {
				k.State = "active"
				changed = true
			} else {
				changed = true
				continue // never used: drop it
			}
		}
		kept = append(kept, k)
	}
	kf.Keys = kept
	for _, k := range kf.Keys {
		if err := l.AddKey(k); err != nil {
			return kf, err
		}
	}
	if l.lastSeqLocked() == 0 && kf.Current != "" {
		if err := l.SetCurrentKID(kf.Current); err != nil {
			return kf, err
		}
	}
	if cur := l.CurrentKID(); kf.Current != cur {
		kf.Current = cur
		changed = true
	}
	if changed {
		if err := saveKeyFile(path, kf); err != nil {
			return kf, err
		}
	}
	return kf, nil
}

func (l *Log) lastSeqLocked() uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lastSeq
}

// RotateKey rotates the audit signing key, recoverably:
//  1. a new random 32-byte key is generated and saved as "pending" (fsync);
//  2. the handover entry is appended, signed by the old key;
//  3. the key file marks the new key active and current, the old one
//     retired (kept: historical entries need it).
//
// A crash after 1 leaves an unused pending key (dropped by OpenKeys); after
// 2, the log already hands over and OpenKeys completes step 3. Nothing is
// ever rewritten.
func RotateKey(l *Log, keyPath, actor, reason string) (KeyInfo, error) {
	kf, err := LoadKeyFile(keyPath)
	if err != nil {
		return KeyInfo{}, err
	}
	for _, k := range kf.Keys {
		if k.State == "pending" {
			return KeyInfo{}, fmt.Errorf("%w: an interrupted rotation is pending; restart to recover it first", ErrBadRotation)
		}
	}
	if strings.TrimSpace(reason) == "" {
		return KeyInfo{}, fmt.Errorf("%w: a reason is required", ErrBadRotation)
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return KeyInfo{}, err
	}
	nk := KeyInfo{ID: "k" + strconv.Itoa(len(kf.Keys)+1), Key: key, CreatedAt: time.Now().UTC(), State: "pending"}
	kf.Keys = append(kf.Keys, nk)
	if err := saveKeyFile(keyPath, kf); err != nil {
		return KeyInfo{}, fmt.Errorf("audit: saving the new key: %w", err)
	}
	if err := l.AddKey(nk); err != nil {
		return KeyInfo{}, err
	}
	if err := l.rotate(actor, reason, nk.ID); err != nil {
		return KeyInfo{}, err
	}
	for i := range kf.Keys {
		switch kf.Keys[i].ID {
		case nk.ID:
			kf.Keys[i].State = "active"
		default:
			if kf.Keys[i].State == "active" {
				kf.Keys[i].State = "retired"
			}
		}
	}
	kf.Current = nk.ID
	if err := saveKeyFile(keyPath, kf); err != nil {
		// The log already hands over; OpenKeys completes this at the next
		// start. Signing continues with the new key now.
		return nk, fmt.Errorf("audit: rotated, but recording it in the key file failed (recovered at the next start): %w", err)
	}
	nk.State = "active"
	return nk, nil
}

// RevokeKey marks a key compromised from now: verification refuses any
// entry it signs after this moment. The key stays (earlier entries still
// verify with it). Revoking the current key requires rotating first.
func RevokeKey(l *Log, keyPath, kid string, at time.Time) error {
	kf, err := LoadKeyFile(keyPath)
	if err != nil {
		return err
	}
	if kid == l.CurrentKID() {
		return fmt.Errorf("%w: rotate away from %q before revoking it", ErrBadRotation, kid)
	}
	found := false
	for i := range kf.Keys {
		if kf.Keys[i].ID == kid {
			t := at.UTC()
			kf.Keys[i].RevokedAt = &t
			found = true
			l.mu.Lock()
			if k, ok := l.keys[kid]; ok {
				k.RevokedAt = &t
				l.keys[kid] = k
			}
			l.mu.Unlock()
		}
	}
	if !found {
		return fmt.Errorf("%w: %q", ErrMissingKey, kid)
	}
	return saveKeyFile(keyPath, kf)
}
