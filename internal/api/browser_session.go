package api

// Browser sessions. The dashboard exchanges an API key once for a session
// cookie, so the key never sits in web storage where any script on the page
// could read it. The cookie is HttpOnly and SameSite=Strict. The session is
// a signed, expiring reference to the key: the key's principal, grants,
// ceiling and revocation still decide every request, so revoking the key
// ends its sessions. Writes made with a session must carry a header that a
// cross-site page cannot send, and must not come from another origin.

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/auth"
)

const (
	// sessionCookie carries the session token.
	sessionCookie = "gubern_session"
	// sessionGuardHeader must be present on every write made with a session.
	// A page on another origin can't add a custom header without a CORS
	// preflight, which this API never grants.
	sessionGuardHeader = "X-Gubern-Request"

	sessionTTL         = 12 * time.Hour
	sessionRememberTTL = 30 * 24 * time.Hour
	sessionVersion     = "v1"
)

// browserSessions signs and checks session tokens:
// "v1.<key id>.<expiry unix>.<nonce>.<hmac-sha256 hex>".
type browserSessions struct {
	key []byte

	mu sync.Mutex
	// ended holds sessions signed out before they expired (nonce → expiry).
	// It is per node: in a cluster a signed-out session stops at once on the
	// node that handled the sign-out and elsewhere when it expires or its
	// key is revoked.
	ended map[string]time.Time
}

// randRead fills b with random bytes.
func randRead(b []byte) error {
	_, err := rand.Read(b)
	return err
}

func newBrowserSessions(key []byte) *browserSessions {
	return &browserSessions{key: append([]byte(nil), key...), ended: map[string]time.Time{}}
}

func (b *browserSessions) mac(body string) string {
	m := hmac.New(sha256.New, b.key)
	m.Write([]byte(body))
	return hex.EncodeToString(m.Sum(nil))
}

// issue returns a token for keyID that expires after ttl.
func (b *browserSessions) issue(keyID string, ttl time.Duration, now time.Time) (string, time.Time, error) {
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return "", time.Time{}, err
	}
	exp := now.Add(ttl)
	body := strings.Join([]string{sessionVersion, keyID, strconv.FormatInt(exp.Unix(), 10), hex.EncodeToString(nonce)}, ".")
	return body + "." + b.mac(body), exp, nil
}

// verify checks a token's signature, expiry and that it wasn't signed out.
func (b *browserSessions) verify(token string, now time.Time) (keyID, nonce string, exp time.Time, ok bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 5 || parts[0] != sessionVersion || parts[1] == "" {
		return "", "", time.Time{}, false
	}
	body := strings.Join(parts[:4], ".")
	if subtle.ConstantTimeCompare([]byte(b.mac(body)), []byte(parts[4])) != 1 {
		return "", "", time.Time{}, false
	}
	unix, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		return "", "", time.Time{}, false
	}
	exp = time.Unix(unix, 0)
	if !now.Before(exp) {
		return "", "", time.Time{}, false
	}
	b.mu.Lock()
	_, gone := b.ended[parts[3]]
	b.mu.Unlock()
	if gone {
		return "", "", time.Time{}, false
	}
	return parts[1], parts[3], exp, true
}

// end signs a session out; the record is dropped once the token would have
// expired anyway.
func (b *browserSessions) end(nonce string, exp, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for n, e := range b.ended {
		if !now.Before(e) {
			delete(b.ended, n)
		}
	}
	b.ended[nonce] = exp
}

// SetSessionKey sets the key that signs browser sessions. With a stable key
// sessions survive a restart; in a cluster every node needs the same key.
// Without it a random key is used and sessions end when the process does.
func (s *Server) SetSessionKey(key []byte) {
	if len(key) >= 16 {
		s.sessions = newBrowserSessions(key)
	}
}

// sessionUser authenticates a request by its session cookie. It reports
// false when there is no cookie, the token is bad or expired, or the key
// behind it is gone.
func (s *Server) sessionUser(r *http.Request) (auth.User, bool) {
	if s.sessions == nil || s.keys == nil {
		return auth.User{}, false
	}
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return auth.User{}, false
	}
	keyID, _, _, ok := s.sessions.verify(c.Value, time.Now())
	if !ok {
		return auth.User{}, false
	}
	key, live := s.keys.Lookup(keyID)
	if !live {
		return auth.User{}, false
	}
	return auth.User{ID: key.UserID, OrgID: key.OrgID, Roles: key.Roles, KeyID: key.ID}, true
}

// sessionWriteAllowed reports whether a request authenticated by a session
// cookie may change state: reads always may; writes need the guard header
// and must not come from another site.
func sessionWriteAllowed(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			return true
		}
		// A WebSocket upgrade opens a live channel (the Studio terminal is a
		// shell), and a browser sends the Strict cookie to another port of
		// the same host, which is same-site: the page must be this origin.
		// Browsers can't add the guard header to an upgrade; they always
		// send Origin.
		origin := r.Header.Get("Origin")
		if origin == "" {
			return false
		}
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
			return false
		}
		u, err := url.Parse(origin)
		return err == nil && strings.EqualFold(u.Host, r.Host)
	}
	if r.Header.Get(sessionGuardHeader) == "" {
		return false
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		return false
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || !strings.EqualFold(u.Host, r.Host) {
			return false
		}
	}
	return true
}

type sessionRequest struct {
	// Remember keeps the session for 30 days instead of 12 hours.
	Remember bool `json:"remember"`
}

// handleSessionCreate serves POST /api/session: the caller presents an API
// key in the Authorization header and gets a session cookie for it.
func (s *Server) handleSessionCreate(w http.ResponseWriter, r *http.Request) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok || user.KeyID == "" || !hasHeaderCredential(r) {
		// A session can't mint another session, and only an API key can open one.
		s.writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "present an API key to sign in", "reason": "key-required"})
		return
	}
	if deviceFrom(r.Context()) != "" {
		s.writeJSON(w, http.StatusForbidden, map[string]string{"error": "a paired device's credential can't open a browser session", "reason": "device-credential"})
		return
	}
	if s.sessions == nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "browser sessions are not configured", "reason": "sessions-not-configured"})
		return
	}
	var req sessionRequest
	if r.Body != nil {
		// An empty body is fine: the defaults apply.
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&req)
	}
	ttl := sessionTTL
	if req.Remember {
		ttl = sessionRememberTTL
	}
	// A session is a new credential: its audit record first (D19; E3 round 2, R2-5).
	if !s.requireAudit(w, r, "session.start.intent", user.KeyID, map[string]any{"remember": req.Remember}) {
		return
	}
	token, exp, err := s.sessions.issue(user.KeyID, ttl, time.Now())
	if err != nil {
		s.log.Error("issuing a browser session failed", "err", err)
		s.writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not start a session"})
		return
	}
	http.SetCookie(w, s.sessionCookieFor(r, token, exp))
	s.audit(principalID(r), "session.started", user.KeyID, map[string]any{"remember": req.Remember})
	s.writeJSON(w, http.StatusOK, map[string]any{"expires_at": exp.UTC()})
}

// handleSessionEnd serves DELETE /api/session: signs the session out and
// clears the cookie. It succeeds whether or not a session was presented.
func (s *Server) handleSessionEnd(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil && s.sessions != nil {
		if keyID, nonce, exp, ok := s.sessions.verify(c.Value, time.Now()); ok {
			s.sessions.end(nonce, exp, time.Now())
			s.audit(principalID(r), "session.ended", keyID, nil)
		}
	}
	gone := s.sessionCookieFor(r, "", time.Unix(0, 0))
	gone.MaxAge = -1
	http.SetCookie(w, gone)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) sessionCookieFor(r *http.Request, value string, exp time.Time) *http.Cookie {
	return &http.Cookie{
		Name:     sessionCookie,
		Value:    value,
		Path:     "/",
		Expires:  exp,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		// Marked Secure whenever the request arrived over TLS, so it is never
		// sent in the clear afterwards.
		Secure: r.TLS != nil,
	}
}
