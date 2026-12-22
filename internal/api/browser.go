package api

import (
	"context"
	"errors"
	"net/http"
)

// Browser sessions for the dashboard's browser workspace (doc 37). The API
// doesn't import the browser runtime (an effector; archtest): the reviewed
// wiring in cmd adapts it to BrowserSessions. Every route is scoped to the
// caller's own sessions: another principal's session is "not found".
// Nothing here acts on a page: the view is a screenshot with the agent's
// cursor, and close (audited first) stops the browser and deletes its
// profile.

// BrowserSessions is the dashboard's view of the browser runtime.
type BrowserSessions interface {
	// List returns the principal's sessions and the limits (JSON values).
	List(principal string) (sessions any, limits map[string]any)
	// Detail returns one session's state and history.
	Detail(id, principal string) (any, error)
	// View returns a JPEG of the page with the agent's cursor.
	View(ctx context.Context, id, principal string) ([]byte, error)
	// Close closes the session and reports whether cleanup was verified.
	Close(id, principal, reason string) (bool, error)
	// RunEnded applies a run's end to its sessions.
	RunEnded(runID, status string)
}

// Browser view errors (the adapter maps the runtime's to these).
var (
	ErrBrowserNoSession = errors.New("no such browser session")
	ErrBrowserGone      = errors.New("the browser session ended")
)

// SetBrowser wires the browser sessions (nil: the routes answer 503/empty).
func (s *Server) SetBrowser(b BrowserSessions) { s.browser = b }

func (s *Server) browserErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrBrowserGone):
		s.writeJSON(w, http.StatusGone, map[string]string{"error": err.Error(), "reason": "session-ended"})
	default:
		// Someone else's session and no session look the same.
		s.writeJSON(w, http.StatusNotFound, map[string]string{"error": ErrBrowserNoSession.Error(), "reason": "no-session"})
	}
}

func (s *Server) browserAvailable(w http.ResponseWriter) bool {
	if s.browser == nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "the browser isn't available on this server", "reason": "browser-unavailable"})
		return false
	}
	return true
}

// handleBrowserSessions serves GET /api/browser/sessions.
func (s *Server) handleBrowserSessions(w http.ResponseWriter, r *http.Request) {
	if s.browser == nil {
		s.writeJSON(w, http.StatusOK, map[string]any{"available": false, "sessions": []any{}})
		return
	}
	list, limits := s.browser.List(principalID(r))
	s.writeJSON(w, http.StatusOK, map[string]any{"available": true, "sessions": list, "limits": limits})
}

// handleBrowserSession serves GET /api/browser/sessions/{id}.
func (s *Server) handleBrowserSession(w http.ResponseWriter, r *http.Request) {
	if !s.browserAvailable(w) {
		return
	}
	d, err := s.browser.Detail(r.PathValue("id"), principalID(r))
	if err != nil {
		s.browserErr(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, d)
}

// handleBrowserView serves GET /api/browser/sessions/{id}/view.
func (s *Server) handleBrowserView(w http.ResponseWriter, r *http.Request) {
	if !s.browserAvailable(w) {
		return
	}
	jpg, err := s.browser.View(r.Context(), r.PathValue("id"), principalID(r))
	if err != nil {
		s.browserErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(jpg)
}

// handleBrowserClose serves POST /api/browser/sessions/{id}/close.
func (s *Server) handleBrowserClose(w http.ResponseWriter, r *http.Request) {
	if !s.browserAvailable(w) {
		return
	}
	id := r.PathValue("id")
	if _, err := s.browser.Detail(id, principalID(r)); err != nil {
		s.browserErr(w, err)
		return
	}
	if !s.requireAudit(w, r, "browser.session.close", id, nil) {
		return
	}
	ok, err := s.browser.Close(id, principalID(r), "closed by the owner in the dashboard")
	if err != nil {
		s.browserErr(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"closed": true, "cleanup_verified": ok})
}
