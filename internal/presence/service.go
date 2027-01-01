package presence

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

// Lifetimes. Short on purpose: a confirmation is for something the person
// is doing now.
const (
	// RequestTTL is how long a request waits to be confirmed.
	RequestTTL = 5 * time.Minute
	// CeremonyTTL is how long one challenge is valid.
	CeremonyTTL = 2 * time.Minute
	// ProofTTL is how long a confirmed request waits to be consumed.
	ProofTTL = 2 * time.Minute
	// maxPending bounds the requests held at once.
	maxPending = 32
	// maxFailures is how many failed ceremonies burn a request.
	maxFailures = 3
	// maxPerSession bounds the requests one dashboard session holds.
	maxPerSession = 8
)

// KindEnroll and KindRevoke are the credential-management operations.
const (
	KindEnroll = "presence_enroll"
	KindRevoke = "presence_revoke"
)

// Errors. Callers show the message; none of them carries a secret.
var (
	ErrNotEnrolled       = errors.New("presence: no authenticator is enrolled for this owner")
	ErrWrongOwner        = errors.New("presence: the credentials belong to another owner (owner transfer isn't supported)")
	ErrUnknownRequest    = errors.New("presence: no such confirmation request (it may have expired, been used, or the server restarted)")
	ErrExpired           = errors.New("presence: the confirmation request expired")
	ErrNotVerified       = errors.New("presence: the request hasn't been confirmed on this computer")
	ErrOperationChanged  = errors.New("presence: the operation changed after it was confirmed; confirm it again")
	ErrWrongSession      = errors.New("presence: the request belongs to another session or owner")
	ErrAssertion         = errors.New("presence: the authenticator's response didn't verify")
	ErrPolicy            = errors.New("presence: the authenticator doesn't meet the policy")
	ErrCode              = errors.New("presence: the enrollment code is wrong, used or expired")
	ErrNeedAssertion     = errors.New("presence: confirm with an enrolled authenticator first")
	ErrLastCredential    = errors.New("presence: this is the only active authenticator; use the recovery procedure instead")
	ErrBusy              = errors.New("presence: too many confirmation requests at once")
	ErrAudit             = errors.New("presence: the audit record can't be written, so nothing was changed")
	ErrNoCeremony        = errors.New("presence: no ceremony in progress (start it from the page)")
	ErrAlreadyConfirmed  = errors.New("presence: the request was already confirmed")
	ErrUnknownCredential = errors.New("presence: no such active credential")
)

// AuditFunc records a security event durably. An error means it wasn't
// recorded; presence then refuses the change (decision D19).
type AuditFunc func(actor, action, resource string, detail map[string]any) error

// Config configures a Service.
type Config struct {
	// Port is the dedicated listener's port; the origin is
	// http://localhost:<Port> and the RP ID "localhost".
	Port int
	// StorePath is the credential file; CodePath the enrollment-code file.
	StorePath, CodePath string
	// AllowBackupEligible admits credentials that can be synced to other
	// devices (passkeys). Off by default: device-bound only.
	AllowBackupEligible bool
	// Audit records every enrollment, revocation, confirmation and refusal.
	Audit AuditFunc
	// Now is the clock (tests).
	Now func() time.Time
}

// Service is the presence verifier.
type Service struct {
	cfg    Config
	wa     *webauthn.WebAuthn
	store  *Store
	origin string
	host   string

	mu   sync.Mutex
	reqs map[string]*request
}

type request struct {
	id      string
	op      Operation
	hash    string
	session string // SHA-256 of the dashboard session nonce, never the nonce
	created time.Time
	expires time.Time

	// The ceremony in progress: its challenge lives only here, and is used
	// up by the first finish attempt, good or bad.
	ceremony    *webauthn.SessionData
	ceremonyFor string // "assert" or "enroll"
	ceremonyExp time.Time
	failures    int

	verified   bool
	verifiedAt time.Time
	credID     string

	// enrollment
	codeOK   bool
	recovery bool
	codeHash string
	enrolled bool
}

// New builds the service; it doesn't listen (see Listen).
func New(cfg Config) (*Service, error) {
	if cfg.Port <= 0 || cfg.Port > 65535 {
		return nil, fmt.Errorf("presence: bad port %d", cfg.Port)
	}
	if cfg.StorePath == "" || cfg.CodePath == "" {
		return nil, errors.New("presence: StorePath and CodePath are required")
	}
	if cfg.Audit == nil {
		return nil, errors.New("presence: an audit function is required")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	host := "localhost:" + strconv.Itoa(cfg.Port)
	origin := "http://" + host
	wa, err := webauthn.New(&webauthn.Config{
		RPID:                  "localhost",
		RPDisplayName:         "Gubern",
		RPOrigins:             []string{origin},
		AttestationPreference: protocol.PreferNoAttestation,
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			AuthenticatorAttachment: protocol.Platform,
			ResidentKey:             protocol.ResidentKeyRequirementDiscouraged,
			UserVerification:        protocol.VerificationRequired,
		},
		Timeouts: webauthn.TimeoutsConfig{
			Login:        webauthn.TimeoutConfig{Enforce: true, Timeout: CeremonyTTL, TimeoutUVD: CeremonyTTL},
			Registration: webauthn.TimeoutConfig{Enforce: true, Timeout: CeremonyTTL, TimeoutUVD: CeremonyTTL},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("presence: %w", err)
	}
	st, err := OpenStore(cfg.StorePath)
	if err != nil {
		return nil, err
	}
	return &Service{cfg: cfg, wa: wa, store: st, origin: origin, host: host, reqs: map[string]*request{}}, nil
}

// Origin is the confirmation page's origin.
func (s *Service) Origin() string { return s.origin }

// confirmURL is where the person confirms request id. The ID goes in the
// fragment, which the browser never sends to the server or in a Referer.
func (s *Service) confirmURL(id string) string { return s.origin + "/confirm#" + id }

func randomID(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func sessionHash(nonce string) string {
	sum := sha256.Sum256([]byte("gubern.presence.session\x00" + nonce))
	return hex.EncodeToString(sum[:])
}

// RequestInfo is what the main API returns to the dashboard.
type RequestInfo struct {
	ID         string    `json:"presence_id"`
	Hash       string    `json:"action_hash"`
	Expires    time.Time `json:"expires"`
	ConfirmURL string    `json:"confirm_url"`
}

// NewRequest holds op for confirmation by its owner, bound to the dashboard
// session it came from.
func (s *Service) NewRequest(op Operation, sessionNonce string) (RequestInfo, error) {
	if err := op.Validate(); err != nil {
		return RequestInfo{}, err
	}
	if sessionNonce == "" {
		return RequestInfo{}, ErrWrongSession
	}
	if o := s.store.Owner(); o != "" && o != op.Owner {
		return RequestInfo{}, ErrWrongOwner
	}
	if op.Kind != KindEnroll && s.store.ActiveCount(op.Owner) == 0 {
		return RequestInfo{}, ErrNotEnrolled
	}
	now := s.cfg.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked(now)
	if len(s.reqs) >= maxPending {
		return RequestInfo{}, ErrBusy
	}
	// Per session too (review finding 5): one session can't fill the table
	// and lock the owner's other sessions out.
	sh, mine := sessionHash(sessionNonce), 0
	for _, q := range s.reqs {
		if q.session == sh && !q.enrolled {
			mine++
		}
	}
	if mine >= maxPerSession {
		return RequestInfo{}, ErrBusy
	}
	r := &request{id: randomID(18), op: op, hash: op.Hash(), session: sessionHash(sessionNonce), created: now, expires: now.Add(RequestTTL)}
	s.reqs[r.id] = r
	return RequestInfo{ID: r.id, Hash: r.hash, Expires: r.expires, ConfirmURL: s.confirmURL(r.id)}, nil
}

func (s *Service) sweepLocked(now time.Time) {
	for id, r := range s.reqs {
		if now.After(r.expires) || (r.verified && now.Sub(r.verifiedAt) > ProofTTL) {
			delete(s.reqs, id)
		}
	}
}

// get returns a live request under s.mu.
func (s *Service) getLocked(id string, now time.Time) (*request, error) {
	r, ok := s.reqs[id]
	if !ok {
		return nil, ErrUnknownRequest
	}
	if now.After(r.expires) {
		delete(s.reqs, id)
		return nil, ErrExpired
	}
	return r, nil
}

// Status reports a request's state to the session that made it: "pending",
// "verified" or "enrolled".
func (s *Service) Status(id, owner, sessionNonce string) (string, error) {
	now := s.cfg.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.getLocked(id, now)
	if err != nil {
		return "", err
	}
	if r.op.Owner != owner || subtle.ConstantTimeCompare([]byte(r.session), []byte(sessionHash(sessionNonce))) != 1 {
		return "", ErrWrongSession
	}
	switch {
	case r.enrolled:
		return "enrolled", nil
	case r.verified:
		return "verified", nil
	}
	return "pending", nil
}

// Proof is a consumed confirmation.
type Proof struct {
	RequestID    string
	Hash         string
	Kind         string
	Params       map[string]string
	CredentialID string
	VerifiedAt   time.Time
}

// Consume uses up a confirmed request, once, for the operation whose hash
// is given: the caller rebuilds the operation from the current state, so an
// operation that changed since it was shown gets a different hash and is
// refused.
func (s *Service) Consume(id, owner, sessionNonce, hash string) (Proof, error) {
	now := s.cfg.Now()
	s.mu.Lock()
	r, err := s.getLocked(id, now)
	if err != nil {
		s.mu.Unlock()
		return Proof{}, err
	}
	if r.op.Owner != owner || subtle.ConstantTimeCompare([]byte(r.session), []byte(sessionHash(sessionNonce))) != 1 {
		s.mu.Unlock()
		return Proof{}, ErrWrongSession
	}
	if r.op.Kind == KindEnroll {
		s.mu.Unlock()
		return Proof{}, ErrUnknownRequest
	}
	if subtle.ConstantTimeCompare([]byte(r.hash), []byte(hash)) != 1 {
		delete(s.reqs, id)
		s.mu.Unlock()
		_ = s.cfg.Audit(owner, "presence.refused", r.op.Kind, map[string]any{"why": "operation changed after confirmation", "confirmed_hash": r.hash, "now_hash": hash})
		return Proof{}, ErrOperationChanged
	}
	if !r.verified {
		s.mu.Unlock()
		return Proof{}, ErrNotVerified
	}
	if now.Sub(r.verifiedAt) > ProofTTL {
		delete(s.reqs, id)
		s.mu.Unlock()
		return Proof{}, ErrExpired
	}
	delete(s.reqs, id)
	s.mu.Unlock()
	// The credential that confirmed it must still be active and the owner's
	// (review finding 3: a revoke or recovery between verification and
	// consumption must win).
	active := false
	for _, c := range s.store.Credentials(owner) {
		if c.ID == r.credID && c.Active() {
			active = true
		}
	}
	if !active {
		return Proof{}, ErrUnknownCredential
	}
	params := map[string]string{}
	for k, v := range r.op.Params {
		params[k] = v
	}
	return Proof{RequestID: r.id, Hash: r.hash, Kind: r.op.Kind, Params: params, CredentialID: r.credID, VerifiedAt: r.verifiedAt}, nil
}

// View is what the confirmation page shows.
type View struct {
	Operation   Operation        `json:"operation"`
	Hash        string           `json:"action_hash"`
	Expires     time.Time        `json:"expires"`
	Status      string           `json:"status"`
	Credentials []CredentialView `json:"credentials"`
	// Enrollment needs: "code" always; "assertion" when credentials exist
	// (unless the code is a recovery code).
	NeedsAssertion bool   `json:"needs_assertion"`
	Assurance      string `json:"assurance"`
}

// CredentialView is a credential without its key.
type CredentialView struct {
	ID             string     `json:"id"`
	Label          string     `json:"label"`
	AAGUID         string     `json:"aaguid"`
	Attachment     string     `json:"attachment"`
	BackupEligible bool       `json:"backup_eligible"`
	EnrolledAt     time.Time  `json:"enrolled_at"`
	EnrolledBy     string     `json:"enrolled_by"`
	LastUsedAt     *time.Time `json:"last_used_at,omitempty"`
	RevokedAt      *time.Time `json:"revoked_at,omitempty"`
	RevokedWhy     string     `json:"revoked_why,omitempty"`
}

// Assurance says plainly what a confirmation proves.
const Assurance = "Requested: a platform authenticator (Windows Hello) with user verification. " +
	"Verified by the server: the signature with the enrolled key, the origin, the RP ID, and the user-present and user-verified flags. " +
	"Not proven: the hardware or how the user was verified (attestation is not checked)."

func view(c Credential) CredentialView {
	return CredentialView{ID: c.ID, Label: c.Label, AAGUID: c.AAGUID, Attachment: c.Attachment, BackupEligible: c.BackupEligible, EnrolledAt: c.EnrolledAt, EnrolledBy: c.EnrolledBy, LastUsedAt: c.LastUsedAt, RevokedAt: c.RevokedAt, RevokedWhy: c.RevokedWhy}
}

// Credentials lists the owner's credentials (revoked ones included).
func (s *Service) Credentials(owner string) []CredentialView {
	var out []CredentialView
	for _, c := range s.store.Credentials(owner) {
		out = append(out, view(c))
	}
	return out
}

// view is the page's read of a request.
func (s *Service) view(id string) (View, error) {
	now := s.cfg.Now()
	s.mu.Lock()
	r, err := s.getLocked(id, now)
	if err != nil {
		s.mu.Unlock()
		return View{}, err
	}
	v := View{Operation: r.op, Hash: r.hash, Expires: r.expires, Status: "pending", Assurance: Assurance}
	switch {
	case r.enrolled:
		v.Status = "enrolled"
	case r.verified:
		v.Status = "verified"
	}
	owner := r.op.Owner
	isEnroll := r.op.Kind == KindEnroll
	s.mu.Unlock()
	for _, c := range s.store.Credentials(owner) {
		if c.Active() {
			v.Credentials = append(v.Credentials, view(c))
		}
	}
	v.NeedsAssertion = !isEnroll || len(v.Credentials) > 0
	return v, nil
}

// beginAssert starts an assertion ceremony for request id.
func (s *Service) beginAssert(id string) (*protocol.CredentialAssertion, error) {
	now := s.cfg.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.getLocked(id, now)
	if err != nil {
		return nil, err
	}
	if r.verified {
		return nil, ErrAlreadyConfirmed
	}
	u, err := s.store.user(r.op.Owner)
	if err != nil {
		return nil, err
	}
	if len(u.creds) == 0 {
		return nil, ErrNotEnrolled
	}
	opts, sess, err := s.wa.BeginLogin(u,
		webauthn.WithUserVerification(protocol.VerificationRequired),
		webauthn.WithAllowedCredentials(descriptors(u)))
	if err != nil {
		return nil, fmt.Errorf("presence: %w", err)
	}
	r.ceremony, r.ceremonyFor, r.ceremonyExp = sess, "assert", now.Add(CeremonyTTL)
	return opts, nil
}

// takeCeremony removes and returns the ceremony for kind, so a challenge is
// answered at most once.
func (s *Service) takeCeremonyLocked(r *request, kind string, now time.Time) (*webauthn.SessionData, error) {
	sess, k, exp := r.ceremony, r.ceremonyFor, r.ceremonyExp
	r.ceremony, r.ceremonyFor = nil, ""
	if sess == nil || k != kind {
		return nil, ErrNoCeremony
	}
	if now.After(exp) {
		return nil, ErrExpired
	}
	return sess, nil
}

// failLocked counts a failed ceremony; too many burn the request.
func (s *Service) failLocked(r *request) {
	r.failures++
	if r.failures >= maxFailures {
		delete(s.reqs, r.id)
	}
}

// finishAssert verifies the authenticator's response for request id.
func (s *Service) finishAssert(id string, raw []byte) error {
	now := s.cfg.Now()
	s.mu.Lock()
	r, err := s.getLocked(id, now)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	sess, err := s.takeCeremonyLocked(r, "assert", now)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	owner, kind, hash := r.op.Owner, r.op.Kind, r.hash
	s.mu.Unlock()

	cred, verr := s.verifyAssertion(owner, *sess, raw)
	if verr != nil {
		s.mu.Lock()
		if cur, ok := s.reqs[id]; ok && cur == r {
			s.failLocked(r)
		}
		s.mu.Unlock()
		_ = s.cfg.Audit(owner, "presence.refused", kind, map[string]any{"why": verr.Error(), "action_hash": hash})
		return verr
	}
	if err := s.cfg.Audit(owner, "presence.verified", kind, map[string]any{"action_hash": hash, "credential": cred}); err != nil {
		return ErrAudit
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.reqs[id]
	if !ok || cur != r {
		return ErrUnknownRequest
	}
	r.verified, r.verifiedAt, r.credID = true, now, cred
	return nil
}

// verifyAssertion runs the library's verification (challenge, origin, RP
// ID, signature, UP, UV, allowed credentials, user handle) and then checks
// again, here, the parts this design depends on.
func (s *Service) verifyAssertion(owner string, sess webauthn.SessionData, raw []byte) (string, error) {
	parsed, err := protocol.ParseCredentialRequestResponseBytes(raw)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrAssertion, errText(err))
	}
	flags := parsed.Response.AuthenticatorData.Flags
	if !flags.HasUserPresent() {
		return "", fmt.Errorf("%w: user presence (UP) wasn't asserted", ErrAssertion)
	}
	if !flags.HasUserVerified() {
		return "", fmt.Errorf("%w: user verification (UV) wasn't performed", ErrAssertion)
	}
	u, err := s.store.user(owner)
	if err != nil {
		return "", err
	}
	if sess.UserVerification != protocol.VerificationRequired || !bytes.Equal(sess.UserID, u.handle) {
		return "", fmt.Errorf("%w: the ceremony doesn't match", ErrAssertion)
	}
	got, err := s.wa.ValidateLogin(u, sess, parsed)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrAssertion, errText(err))
	}
	if got.Authenticator.CloneWarning {
		return "", fmt.Errorf("%w: the sign counter went backwards (a cloned authenticator?)", ErrAssertion)
	}
	if !s.cfg.AllowBackupEligible && flags.HasBackupEligible() {
		return "", fmt.Errorf("%w: the credential can be synced to other devices", ErrPolicy)
	}
	id := base64.RawURLEncoding.EncodeToString(got.ID)
	used := s.cfg.Now().UTC()
	err = s.store.update(func(f *storeFile) error {
		for i := range f.Credentials {
			c := &f.Credentials[i]
			if c.ID == id {
				if !c.Active() || c.Owner != owner {
					return ErrUnknownCredential
				}
				c.SignCount = got.Authenticator.SignCount
				c.LastUsedAt = &used
				return nil
			}
		}
		return ErrUnknownCredential
	})
	if err != nil {
		return "", err
	}
	return id, nil
}

func errText(err error) string {
	var pe *protocol.Error
	if errors.As(err, &pe) {
		if pe.Details != "" {
			return pe.Details
		}
		return pe.Type
	}
	return err.Error()
}

// beginEnroll checks the one-time code and starts a registration ceremony.
// When credentials exist and the code isn't a recovery code, the request
// must first be confirmed by an enrolled authenticator (ErrNeedAssertion).
func (s *Service) beginEnroll(id, code string) (*protocol.CredentialCreation, error) {
	now := s.cfg.Now()
	s.mu.Lock()
	r, err := s.getLocked(id, now)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	if r.op.Kind != KindEnroll || r.enrolled {
		s.mu.Unlock()
		return nil, ErrUnknownRequest
	}
	owner := r.op.Owner
	s.mu.Unlock()

	ec, err := checkCode(s.cfg.CodePath, code, now)
	if err != nil {
		_ = s.cfg.Audit(owner, "presence.refused", KindEnroll, map[string]any{"why": "enrollment code refused"})
		s.mu.Lock()
		s.failLocked(r)
		s.mu.Unlock()
		return nil, err
	}
	u, err := s.store.user(owner)
	if err != nil {
		return nil, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if cur, ok := s.reqs[id]; !ok || cur != r {
		return nil, ErrUnknownRequest
	}
	r.codeOK, r.recovery, r.codeHash = true, ec.Recover, ec.Hash
	if len(u.creds) > 0 && !ec.Recover && !r.verified {
		return nil, ErrNeedAssertion
	}
	opts, sess, err := s.wa.BeginRegistration(u,
		webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{
			AuthenticatorAttachment: protocol.Platform,
			ResidentKey:             protocol.ResidentKeyRequirementDiscouraged,
			UserVerification:        protocol.VerificationRequired,
		}),
		webauthn.WithConveyancePreference(protocol.PreferNoAttestation),
		webauthn.WithExclusions(descriptors(u)))
	if err != nil {
		return nil, fmt.Errorf("presence: %w", err)
	}
	r.ceremony, r.ceremonyFor, r.ceremonyExp = sess, "enroll", now.Add(CeremonyTTL)
	return opts, nil
}

// finishEnroll verifies the new credential, uses up the code and stores it.
func (s *Service) finishEnroll(id string, raw []byte) (CredentialView, error) {
	now := s.cfg.Now()
	s.mu.Lock()
	r, err := s.getLocked(id, now)
	if err != nil {
		s.mu.Unlock()
		return CredentialView{}, err
	}
	sess, err := s.takeCeremonyLocked(r, "enroll", now)
	if err != nil {
		s.mu.Unlock()
		return CredentialView{}, err
	}
	if !r.codeOK {
		s.mu.Unlock()
		return CredentialView{}, ErrCode
	}
	op, recovery, codeHash, assertedBy := r.op, r.recovery, r.codeHash, r.credID
	s.mu.Unlock()

	fail := func(err error) (CredentialView, error) {
		s.mu.Lock()
		if cur, ok := s.reqs[id]; ok && cur == r {
			s.failLocked(r)
		}
		s.mu.Unlock()
		_ = s.cfg.Audit(op.Owner, "presence.refused", KindEnroll, map[string]any{"why": err.Error()})
		return CredentialView{}, err
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(raw)
	if err != nil {
		return fail(fmt.Errorf("%w: %v", ErrAssertion, errText(err)))
	}
	ad := parsed.Response.AttestationObject.AuthData
	if !ad.Flags.HasUserPresent() || !ad.Flags.HasUserVerified() {
		return fail(fmt.Errorf("%w: enrollment needs user presence and user verification", ErrPolicy))
	}
	if !s.cfg.AllowBackupEligible && ad.Flags.HasBackupEligible() {
		return fail(fmt.Errorf("%w: the credential can be synced to other devices (backup eligible); a device-bound one is required", ErrPolicy))
	}
	// The browser reports the attachment; it isn't signed, so this filters
	// honest mistakes (a security key), not an attacker (doc 36 §7.2). An
	// absent value is refused too (review finding 2).
	if a := parsed.AuthenticatorAttachment; a != protocol.Platform {
		return fail(fmt.Errorf("%w: the authenticator isn't this computer's own (attachment %q)", ErrPolicy, a))
	}
	u, err := s.store.user(op.Owner)
	if err != nil {
		return fail(err)
	}
	if !bytes.Equal(sess.UserID, u.handle) || sess.UserVerification != protocol.VerificationRequired {
		return fail(fmt.Errorf("%w: the ceremony doesn't match", ErrAssertion))
	}
	cred, err := s.wa.CreateCredential(u, *sess, parsed)
	if err != nil {
		return fail(fmt.Errorf("%w: %v", ErrAssertion, errText(err)))
	}
	// The code is used up before the credential is stored: if storing fails
	// the person issues a new code, never reuses one.
	if err := consumeCode(s.cfg.CodePath, codeHash, now); err != nil {
		return fail(err)
	}
	by := "code"
	switch {
	case recovery:
		by = "recovery"
	case assertedBy != "":
		by = "code+assertion"
	}
	transports := make([]string, 0, len(cred.Transport))
	for _, t := range cred.Transport {
		transports = append(transports, string(t))
	}
	rec := Credential{
		ID:                base64.RawURLEncoding.EncodeToString(cred.ID),
		Owner:             op.Owner,
		Label:             op.Params["label"],
		RPID:              "localhost",
		PublicKey:         cred.PublicKey,
		AAGUID:            aaguidString(cred.Authenticator.AAGUID),
		SignCount:         cred.Authenticator.SignCount,
		Attachment:        string(parsed.AuthenticatorAttachment),
		AttestationFormat: cred.AttestationFormat,
		AttestationType:   cred.AttestationType,
		Transports:        transports,
		BackupEligible:    cred.Flags.BackupEligible,
		BackupState:       cred.Flags.BackupState,
		EnrolledAt:        now.UTC(),
		EnrolledBy:        by,
	}
	detail := map[string]any{"credential": rec.ID, "label": rec.Label, "aaguid": rec.AAGUID, "attachment": rec.Attachment, "backup_eligible": rec.BackupEligible, "enrolled_by": by}
	if assertedBy != "" {
		detail["confirmed_by"] = assertedBy
	}
	if err := s.cfg.Audit(op.Owner, "presence.credential_enrolled", rec.ID, detail); err != nil {
		return fail(ErrAudit)
	}
	err = s.store.update(func(f *storeFile) error {
		if f.Owner != "" && f.Owner != op.Owner {
			return ErrWrongOwner
		}
		f.Owner = op.Owner
		f.UserHandle = u.handle
		if recovery {
			for i := range f.Credentials {
				if f.Credentials[i].Active() {
					t := now.UTC()
					f.Credentials[i].RevokedAt = &t
					f.Credentials[i].RevokedWhy = "recovery: replaced by " + rec.ID
				}
			}
		}
		f.Credentials = append(f.Credentials, rec)
		return nil
	})
	if err != nil {
		_ = s.cfg.Audit(op.Owner, "presence.enroll_failed", rec.ID, map[string]any{"why": err.Error()})
		return fail(err)
	}
	if recovery {
		_ = s.cfg.Audit(op.Owner, "presence.recovered", rec.ID, map[string]any{"revoked": "all earlier credentials"})
	}
	s.mu.Lock()
	if cur, ok := s.reqs[id]; ok && cur == r {
		r.enrolled = true
	}
	s.mu.Unlock()
	return view(rec), nil
}

// Revoke revokes credID, given a proof consumed for exactly that: a
// presence_revoke operation whose "credential" parameter is credID. The
// last active credential can't be revoked this way (that would remove the
// only way to confirm anything); the recovery procedure replaces it.
func (s *Service) Revoke(p Proof, owner, credID string) error {
	if p.Kind != KindRevoke || p.Params["credential"] != credID {
		return ErrOperationChanged
	}
	if s.store.ActiveCount(owner) <= 1 {
		return ErrLastCredential
	}
	if err := s.cfg.Audit(owner, "presence.credential_revoked", credID, map[string]any{"confirmed_by": p.CredentialID, "action_hash": p.Hash}); err != nil {
		return ErrAudit
	}
	now := s.cfg.Now().UTC()
	return s.store.update(func(f *storeFile) error {
		if f.Owner != owner {
			return ErrWrongOwner
		}
		active := 0
		for _, c := range f.Credentials {
			if c.Active() {
				active++
			}
		}
		for i := range f.Credentials {
			c := &f.Credentials[i]
			if c.ID == credID && c.Active() {
				if active <= 1 {
					return ErrLastCredential
				}
				c.RevokedAt = &now
				c.RevokedWhy = "revoked by the owner"
				return nil
			}
		}
		return ErrUnknownCredential
	})
}

// RevokeOperation is the operation that revokes credID, for the main API.
func RevokeOperation(owner, credID, label, reason string) Operation {
	return Operation{Kind: KindRevoke, Target: "authenticator " + credID, Summary: "Revoke the authenticator " + strings.TrimSpace(label),
		Params: map[string]string{"credential": credID}, Reason: reason, Owner: owner}
}

// EnrollOperation is the operation that enrolls a new authenticator.
func EnrollOperation(owner, label, reason string) Operation {
	return Operation{Kind: KindEnroll, Target: "this computer's authenticator", Summary: "Enroll an authenticator for at-PC confirmation",
		Params: map[string]string{"label": label}, Reason: reason, Owner: owner}
}
