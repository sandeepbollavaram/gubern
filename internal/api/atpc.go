package api

import (
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/auth"
	"github.com/sandeepbollavaram/vortex/internal/authz"
)

// "At the PC" and step-up re-authentication, for the operations that must
// be done by the owner, in person, at this computer: audit-key rotation now,
// and the break-glass override when it is wired (doc 36 §6.2).
//
// atPC is stricter than "not a paired device":
//   - the plain management listener (no TLS: the TLS listener serves phones
//     and the LAN), from a loopback address, to a loopback Host;
//   - no relay or forwarding headers (the edge, a tunnel or a local proxy
//     always adds them; a client can't remove them);
//   - authenticated by a dashboard session cookie, not by an API key in a
//     header (keys can be held by scripts and tools; a browser session can't
//     be minted from one without the person signing in), with the session
//     write guard (same origin, the request header a cross-site page can't
//     send);
//   - a person, and no paired device.
//
// Step-up: the person re-presents their API key inside that session; the
// session is then fresh for SessionStepUpTTL, for ONE operation.
//
// Limits (third review A1, A2), stated plainly: the step-up factor is the
// same API key that opens a session, so a script on this machine that holds
// the owner's key can open a session, step up and pass atPC. atPC therefore
// proves "holder of the owner's key, on loopback, not via a device or the
// edge", not "a person". A TCP-level forwarder on this machine (ssh -L,
// socat, a raw TCP edge route aimed at the management port) also arrives
// from loopback. Operations gated by atPC must keep a separate human
// approval (audit-key rotation does). Break-glass must not rely on it until
// a factor that can't be scripted exists (WebAuthn user verification /
// Windows Hello) and at-PC operations get their own loopback-only listener.

// SessionStepUpTTL is how long a step-up counts as fresh.
const SessionStepUpTTL = 5 * time.Minute

// Step-up and at-PC errors (reasons the client can show).
var (
	ErrNotAtPC               = errors.New("this can only be done in the dashboard, signed in, at this computer")
	ErrSessionStepUpRequired = errors.New("confirm it's you: enter your API key again")
	errStepUpMismatch        = errors.New("that key doesn't belong to the signed-in person")
	errStepUpNoSession       = errors.New("sign in to the dashboard first")
	errStepUpNeedsAKey       = errors.New("present your API key to confirm")
	errStepUpNotAPerson      = errors.New("only a person can confirm")
)

// sessionStepUps records fresh step-ups by session nonce.
type sessionStepUps struct {
	mu sync.Mutex
	at map[string]time.Time
}

func (s *sessionStepUps) mark(nonce string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.at == nil {
		s.at = map[string]time.Time{}
	}
	for n, t := range s.at {
		if now.Sub(t) > SessionStepUpTTL {
			delete(s.at, n)
		}
	}
	s.at[nonce] = now
}

func (s *sessionStepUps) fresh(nonce string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.at[nonce]
	return ok && now.Sub(t) <= SessionStepUpTTL && !t.After(now.Add(time.Minute))
}

// consume uses up a fresh step-up: one step-up authorizes one operation
// (third review A3), not everything the session does for five minutes.
func (s *sessionStepUps) consume(nonce string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.at[nonce]
	delete(s.at, nonce)
	return ok && now.Sub(t) <= SessionStepUpTTL && !t.After(now.Add(time.Minute))
}

// sessionNonce returns the request's verified session nonce ("" if none).
func (s *Server) sessionNonce(r *http.Request) (string, auth.User, bool) {
	if s.sessions == nil {
		return "", auth.User{}, false
	}
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return "", auth.User{}, false
	}
	keyID, nonce, _, ok := s.sessions.verify(c.Value, time.Now())
	if !ok {
		return "", auth.User{}, false
	}
	u, live := s.sessionUser(r)
	if !live || u.KeyID != keyID {
		return "", auth.User{}, false
	}
	return nonce, u, true
}

// atPC reports whether r comes from the person, in the dashboard, at this
// computer (see the package comment above for every condition).
func (s *Server) atPC(r *http.Request) error {
	if r.TLS != nil || deviceFrom(r.Context()) != "" || !loopbackTrusted(r) {
		return ErrNotAtPC
	}
	// The write guard applies to every at-PC request, reads included (third
	// review A5): the guard header, and no cross-site fetch.
	if hasHeaderCredential(r) || !sessionWriteAllowed(r) || r.Header.Get(sessionGuardHeader) == "" {
		return ErrNotAtPC
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		return ErrNotAtPC
	}
	if _, _, ok := s.sessionNonce(r); !ok {
		return ErrNotAtPC
	}
	if sub := subjectFrom(r.Context()); sub == nil || sub.Kind != authz.Person {
		return ErrNotAtPC
	}
	return nil
}

// requireAtPCStepUp is atPC plus a fresh step-up in this session. It writes
// the refusal (403 with a reason the dashboard acts on) and reports false.
func (s *Server) requireAtPCStepUp(w http.ResponseWriter, r *http.Request, scope authz.Scope) bool {
	who := principalID(r)
	if err := s.atPC(r); err != nil {
		s.deny(w, r, http.StatusForbidden, scope, "not-at-pc", who)
		return false
	}
	nonce, _, _ := s.sessionNonce(r)
	if !s.sessionStepUps.consume(nonce, time.Now()) {
		s.writeJSON(w, http.StatusForbidden, map[string]string{"error": ErrSessionStepUpRequired.Error(), "reason": "step-up-required"})
		return false
	}
	return true
}

// handleSessionStepUp serves POST /api/session/step-up: inside a dashboard session
// the person presents their API key again; if it is the key the session was
// opened with, the session is fresh for SessionStepUpTTL.
func (s *Server) handleSessionStepUp(w http.ResponseWriter, r *http.Request) {
	// With at-PC confirmation on, the key step-up authorizes nothing, so it
	// isn't offered (a stolen key must not look like it helps).
	if s.refusePresenceBroken(w) {
		return
	}
	if s.presence != nil {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "confirm on this computer with Windows Hello instead", "reason": "presence-enabled"})
		return
	}
	nonce, sess, ok := s.sessionNonce(r)
	if !ok {
		s.writeJSON(w, http.StatusUnauthorized, map[string]string{"error": errStepUpNoSession.Error(), "reason": "no-session"})
		return
	}
	user, have := auth.UserFromContext(r.Context())
	if !have || !hasHeaderCredential(r) || user.KeyID == "" {
		s.writeJSON(w, http.StatusUnauthorized, map[string]string{"error": errStepUpNeedsAKey.Error(), "reason": "key-required"})
		return
	}
	if user.KeyID != sess.KeyID {
		s.audit(principalID(r), "session.step_up_refused", sess.KeyID, map[string]any{"reason": "different key"})
		s.writeJSON(w, http.StatusForbidden, map[string]string{"error": errStepUpMismatch.Error(), "reason": "key-mismatch"})
		return
	}
	// The step-up itself happens at the PC too (third review A4): the plain
	// loopback listener, no relay headers, no paired device.
	if deviceFrom(r.Context()) != "" || r.TLS != nil || !loopbackTrusted(r) {
		s.writeJSON(w, http.StatusForbidden, map[string]string{"error": ErrNotAtPC.Error(), "reason": "not-at-pc"})
		return
	}
	if sub := subjectFrom(r.Context()); sub == nil || sub.Kind != authz.Person {
		s.writeJSON(w, http.StatusForbidden, map[string]string{"error": errStepUpNotAPerson.Error(), "reason": "not-a-person"})
		return
	}
	now := time.Now()
	s.sessionStepUps.mark(nonce, now)
	s.audit(principalID(r), "session.stepped_up", sess.KeyID, map[string]any{"fresh_until": now.Add(SessionStepUpTTL).UTC()})
	s.writeJSON(w, http.StatusOK, map[string]any{"fresh_until": now.Add(SessionStepUpTTL).UTC()})
}
