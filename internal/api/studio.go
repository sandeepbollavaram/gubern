package api

import (
	"net/http"

	"github.com/sandeepbollavaram/vortex/internal/authz"
)

// SetStudioHandler wires the Gubern Studio handler tree (mounted under
// /studio/). Studio is a data-plane console (it can run terminals, git, DB
// queries), so it requires a real API key even from localhost — no control-
// plane loopback bypass. When nil, /studio/* returns 404.
//
// The /studio/terminal endpoint is a WebSocket: the key is checked (from the
// Authorization or X-API-Key header) before the upgrade.
func (s *Server) SetStudioHandler(h http.Handler) { s.studioHandler = h }

// handleStudio dispatches /studio/* to the registered studio handler or 404
// when Studio is not configured. The terminal is a shell, and git push and DB
// queries run without the agent's approval gate, so Studio needs
// system:manage from a credential (owner or admin), never loopback trust.
func (s *Server) handleStudio(w http.ResponseWriter, r *http.Request) {
	if s.studioHandler == nil {
		http.NotFound(w, r)
		return
	}
	// Studio's audit entries name the authorized person (R3 G-8).
	named := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.studioHandler.ServeHTTP(w, r.WithContext(authz.WithPrincipal(r.Context(), principalID(r))))
	})
	s.authorizeWith(authz.SystemManage, false, named).ServeHTTP(w, r)
}
