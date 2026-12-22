package presence

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

// Credential is one enrolled authenticator. The public key is stored; no
// secret is.
type Credential struct {
	// ID is the credential ID, base64url without padding.
	ID    string `json:"id"`
	Owner string `json:"owner"`
	Label string `json:"label"`
	RPID  string `json:"rp_id"`
	// PublicKey is the COSE public key from enrollment.
	PublicKey         []byte   `json:"public_key"`
	AAGUID            string   `json:"aaguid"`
	SignCount         uint32   `json:"sign_count"`
	Attachment        string   `json:"attachment"`
	AttestationFormat string   `json:"attestation_format"`
	AttestationType   string   `json:"attestation_type"`
	Transports        []string `json:"transports,omitempty"`
	// BackupEligible and BackupState are the BE and BS flags at enrollment:
	// a backup-eligible credential can be synced to other devices, so it is
	// refused unless the policy allows it.
	BackupEligible bool       `json:"backup_eligible"`
	BackupState    bool       `json:"backup_state"`
	EnrolledAt     time.Time  `json:"enrolled_at"`
	EnrolledBy     string     `json:"enrolled_by"` // "code", "code+assertion", "recovery"
	LastUsedAt     *time.Time `json:"last_used_at,omitempty"`
	RevokedAt      *time.Time `json:"revoked_at,omitempty"`
	RevokedWhy     string     `json:"revoked_why,omitempty"`
}

// Active reports whether the credential can still be used.
func (c Credential) Active() bool { return c.RevokedAt == nil }

// storeFile is the on-disk form.
type storeFile struct {
	Version int `json:"version"`
	// Owner is the principal the credentials belong to. Set at the first
	// enrollment; transferring it isn't supported.
	Owner string `json:"owner,omitempty"`
	// UserHandle is the random WebAuthn user handle for that owner.
	UserHandle  []byte       `json:"user_handle,omitempty"`
	Credentials []Credential `json:"credentials"`
}

// Store keeps the enrolled credentials in one JSON file, written atomically.
// The file is inside Gubern's protected data directory (decision D18): file
// tools can't change it.
type Store struct {
	mu   sync.Mutex
	path string
	f    storeFile
}

// ErrStore is returned when the credential file can't be read or written.
var ErrStore = errors.New("presence: the credential store")

// OpenStore loads path (a missing file is an empty store).
func OpenStore(path string) (*Store, error) {
	s := &Store{path: path, f: storeFile{Version: 1}}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return s, nil
	case err != nil:
		return nil, fmt.Errorf("%w: %v", ErrStore, err)
	}
	if err := json.Unmarshal(b, &s.f); err != nil {
		return nil, fmt.Errorf("%w: %s doesn't parse: %v", ErrStore, path, err)
	}
	if s.f.Version != 1 {
		return nil, fmt.Errorf("%w: unknown version %d", ErrStore, s.f.Version)
	}
	return s, nil
}

// save writes the file durably: temp file, fsync, rename.
func (s *Store) save(f storeFile) error {
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("%w: %v", ErrStore, err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".presence-*")
	if err != nil {
		return fmt.Errorf("%w: %v", ErrStore, err)
	}
	name := tmp.Name()
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return fmt.Errorf("%w: %v", ErrStore, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return fmt.Errorf("%w: %v", ErrStore, err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return fmt.Errorf("%w: %v", ErrStore, err)
	}
	if err := os.Rename(name, s.path); err != nil {
		_ = os.Remove(name)
		return fmt.Errorf("%w: %v", ErrStore, err)
	}
	return nil
}

// update applies fn to a copy and saves it; the in-memory state changes only
// once the file is written.
func (s *Store) update(fn func(f *storeFile) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.f
	next.Credentials = append([]Credential(nil), s.f.Credentials...)
	if err := fn(&next); err != nil {
		return err
	}
	if err := s.save(next); err != nil {
		return err
	}
	s.f = next
	return nil
}

// snapshot returns a copy of the file.
func (s *Store) snapshot() storeFile {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.f
	f.Credentials = append([]Credential(nil), s.f.Credentials...)
	return f
}

// Credentials lists the owner's credentials, revoked ones included.
func (s *Store) Credentials(owner string) []Credential {
	f := s.snapshot()
	if f.Owner != owner {
		return nil
	}
	return f.Credentials
}

// ActiveCount is how many of the owner's credentials can still be used.
func (s *Store) ActiveCount(owner string) int {
	n := 0
	for _, c := range s.Credentials(owner) {
		if c.Active() {
			n++
		}
	}
	return n
}

// Owner is the principal the store belongs to ("" before any enrollment).
func (s *Store) Owner() string { return s.snapshot().Owner }

// waUser adapts the owner to the library's User, with active credentials
// only.
type waUser struct {
	handle []byte
	creds  []webauthn.Credential
}

func (u waUser) WebAuthnID() []byte                         { return u.handle }
func (u waUser) WebAuthnName() string                       { return "owner" }
func (u waUser) WebAuthnDisplayName() string                { return "Gubern owner" }
func (u waUser) WebAuthnCredentials() []webauthn.Credential { return u.creds }

// user builds the library user for owner. For an owner with no store yet it
// returns a fresh handle (saved at enrollment).
func (s *Store) user(owner string) (waUser, error) {
	s.mu.Lock()
	if len(s.f.UserHandle) == 0 {
		// One handle from the first ceremony on, kept in memory until the
		// first enrollment saves it, so begin and finish agree.
		h := make([]byte, 32)
		if _, err := rand.Read(h); err != nil {
			s.mu.Unlock()
			return waUser{}, err
		}
		s.f.UserHandle = h
	}
	s.mu.Unlock()
	f := s.snapshot()
	if f.Owner != "" && f.Owner != owner {
		return waUser{}, ErrWrongOwner
	}
	u := waUser{handle: append([]byte(nil), f.UserHandle...)}
	for _, c := range f.Credentials {
		if !c.Active() {
			continue
		}
		id, err := base64.RawURLEncoding.DecodeString(c.ID)
		if err != nil {
			continue
		}
		u.creds = append(u.creds, webauthn.Credential{
			ID:                id,
			PublicKey:         c.PublicKey,
			AttestationType:   c.AttestationType,
			AttestationFormat: c.AttestationFormat,
			Flags: webauthn.CredentialFlags{
				UserPresent:    true,
				UserVerified:   true,
				BackupEligible: c.BackupEligible,
				BackupState:    c.BackupState,
			},
			Authenticator: webauthn.Authenticator{AAGUID: aaguidBytes(c.AAGUID), SignCount: c.SignCount},
		})
	}
	return u, nil
}

func descriptors(u waUser) []protocol.CredentialDescriptor {
	out := make([]protocol.CredentialDescriptor, 0, len(u.creds))
	for _, c := range u.creds {
		out = append(out, c.Descriptor())
	}
	return out
}

func aaguidBytes(s string) []byte {
	b := make([]byte, 0, 16)
	for i := 0; i+1 < len(s); i++ {
		if s[i] == '-' {
			continue
		}
		var v byte
		for j := 0; j < 2; j++ {
			c := s[i+j]
			switch {
			case c >= '0' && c <= '9':
				v = v<<4 | (c - '0')
			case c >= 'a' && c <= 'f':
				v = v<<4 | (c - 'a' + 10)
			default:
				return nil
			}
		}
		b = append(b, v)
		i++
	}
	if len(b) != 16 {
		return nil
	}
	return b
}

func aaguidString(b []byte) string {
	if len(b) != 16 {
		return ""
	}
	const hexd = "0123456789abcdef"
	out := make([]byte, 0, 36)
	for i, v := range b {
		if i == 4 || i == 6 || i == 8 || i == 10 {
			out = append(out, '-')
		}
		out = append(out, hexd[v>>4], hexd[v&15])
	}
	return string(out)
}
