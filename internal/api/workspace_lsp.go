package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
)

// LSPDiagnoser runs language-server diagnostics for one file of a workspace
// (E12 stage 1, the Studio editor). internal/cmd implements it over the
// agents' lsp_diagnostics tool, so the API never imports the agent runtime
// and both share one confinement rule.
type LSPDiagnoser interface {
	// Diagnose returns the diagnostics of file (relative to dir, or
	// absolute inside it). ErrOutsideWorkspace: the file isn't in dir.
	Diagnose(ctx context.Context, dir, file string) (map[string]any, error)
	// Navigate answers a definition, references or hover query (what) at
	// line and col of file, the lsp_navigate tool's way.
	Navigate(ctx context.Context, dir, file, what string, line, col int) (map[string]any, error)
}

// ErrOutsideWorkspace is a path that resolves outside the workspace.
var ErrOutsideWorkspace = errors.New("the file is outside the workspace")

// SetLSP wires language-server diagnostics for the Studio editor.
func (s *Server) SetLSP(d LSPDiagnoser) { s.lsp = d }

// handleWorkspaceDiagnostics serves GET /api/workspaces/{name}/diagnostics?file=:
// the language server's errors and warnings for one file, confined to the
// workspace. Read-only, so it needs what reading the workspace's git status
// needs (AgentsRead); nothing is written and no command runs except the
// operator's language server.
func (s *Server) handleWorkspaceDiagnostics(w http.ResponseWriter, r *http.Request) {
	_, dir, ok := s.gitDir(w, r)
	if !ok {
		return
	}
	if s.lsp == nil {
		http.Error(w, "language servers aren't available on this server", http.StatusServiceUnavailable)
		return
	}
	file := r.URL.Query().Get("file")
	if file == "" {
		http.Error(w, "file is required", http.StatusBadRequest)
		return
	}
	res, err := s.lsp.Diagnose(r.Context(), dir, file)
	switch {
	case errors.Is(err, ErrOutsideWorkspace):
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error(), "reason": "outside-workspace"})
		return
	case err != nil:
		s.writeJSON(w, http.StatusBadGateway, map[string]string{"error": "the language server failed: " + err.Error(), "reason": "lsp-failed"})
		return
	}
	s.writeJSON(w, http.StatusOK, res)
}

// handleWorkspaceSymbol serves GET /api/workspaces/{name}/symbol?file=&line=
// &col=&what=definition|references|hover: code navigation for the Studio
// editor, confined to the workspace like the diagnostics.
func (s *Server) handleWorkspaceSymbol(w http.ResponseWriter, r *http.Request) {
	_, dir, ok := s.gitDir(w, r)
	if !ok {
		return
	}
	if s.lsp == nil {
		http.Error(w, "language servers aren't available on this server", http.StatusServiceUnavailable)
		return
	}
	q := r.URL.Query()
	file, what := q.Get("file"), q.Get("what")
	line, lerr := strconv.Atoi(q.Get("line"))
	col, cerr := strconv.Atoi(q.Get("col"))
	if file == "" || lerr != nil || cerr != nil || line < 1 || col < 1 || (what != "definition" && what != "references" && what != "hover") {
		http.Error(w, "file, line, col (from 1) and what (definition, references or hover) are required", http.StatusBadRequest)
		return
	}
	res, err := s.lsp.Navigate(r.Context(), dir, file, what, line, col)
	switch {
	case errors.Is(err, ErrOutsideWorkspace):
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error(), "reason": "outside-workspace"})
		return
	case err != nil:
		s.writeJSON(w, http.StatusBadGateway, map[string]string{"error": "the language server failed: " + err.Error(), "reason": "lsp-failed"})
		return
	}
	s.writeJSON(w, http.StatusOK, res)
}
