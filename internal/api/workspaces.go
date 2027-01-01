package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/sandeepbollavaram/vortex/internal/pathguard"
	"github.com/sandeepbollavaram/vortex/internal/sandbox"
)

// Workspaces: the folders agent runs can work in. The server's default
// folder is always one; an operator (workspaces:manage) adds others. A
// submit picks one by name, and the API resolves the name to the folder, so
// a client never hands the agent an arbitrary path. Listing needs
// agents:read; changes are audited.

// WorkspaceInfo is one workspace.
type WorkspaceInfo struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Default bool   `json:"default,omitempty"`
	Exists  bool   `json:"exists"`
}

// Errors a WorkspacesBackend returns.
var (
	ErrWorkspaceNotFound = errors.New("workspace not found")
	// ErrWorkspaceInput marks a request the caller can fix; its message is
	// safe to show.
	ErrWorkspaceInput = errors.New("workspace")
)

// WorkspacesBackend keeps the workspace list.
type WorkspacesBackend interface {
	List() ([]WorkspaceInfo, error)
	// Resolve returns the folder of the named workspace ("" = default).
	Resolve(name string) (string, error)
	Add(name, path string) (WorkspaceInfo, error)
	Remove(name string) error
}

// SetWorkspaces wires the workspace list.
func (s *Server) SetWorkspaces(b WorkspacesBackend) { s.workspaces = b }

// WithWorkspaceSandbox keeps the revoker with the store it belongs to.
func WithWorkspaceSandbox(b WorkspacesBackend, box sandbox.Sandbox) WorkspacesBackend {
	if revoker, ok := box.(sandbox.GrantRevoker); ok {
		return &revokingWorkspaces{WorkspacesBackend: b, revoker: revoker}
	}
	return b
}

type revokingWorkspaces struct {
	WorkspacesBackend
	revoker sandbox.GrantRevoker
	mu      sync.Mutex // don't reuse a name between lookup, removal and cleanup
}

func (b *revokingWorkspaces) Add(name, path string) (WorkspaceInfo, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	ws, err := b.WorkspacesBackend.Add(name, path)
	if r, ok := b.revoker.(sandbox.WorkspaceRetirer); ok && err == nil {
		r.AdmitWorkspace(ws.Path)
	}
	return ws, err
}

func (b *revokingWorkspaces) removeAndRevoke(name string) (removeErr, revokeErr error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	// Resolve rejects a missing folder. List still has its recorded path.
	list, lookupErr := b.List()
	var path string
	for _, ws := range list {
		if ws.Name == name {
			path = ws.Path
			break
		}
	}
	if err := b.Remove(name); err != nil {
		return err, nil
	}
	if lookupErr != nil || path == "" {
		return nil, errors.New("workspace removed but its path was unavailable for grant cleanup")
	}
	// Another entry for the same folder (the default one, say) keeps it in
	// use: its permission is renewed by that workspace's next command.
	shared := slices.ContainsFunc(list, func(ws WorkspaceInfo) bool {
		return ws.Name != name && pathguard.SameFolder(ws.Path, path)
	})
	if r, ok := b.revoker.(sandbox.WorkspaceRetirer); ok && !shared {
		return nil, r.RetireWorkspace(path)
	}
	return nil, b.revoker.RevokeWorkspace(path)
}

// SetSandboxInfo records the boundary terminal commands run in (Phase 4), so
// the Workspaces page can say what it does and doesn't do on this server.
func (s *Server) SetSandboxInfo(info sandbox.Info) { s.sandboxInfo = &info }

func (s *Server) handleWorkspacesList(w http.ResponseWriter, _ *http.Request) {
	// terminal: the opt-in Studio terminal (GUBERN_STUDIO_WORKSPACE) is on,
	// so the Studio page may open it (system:manage, same origin).
	body := map[string]any{"workspaces": []WorkspaceInfo{}, "terminal": s.studioHandler != nil}
	if s.sandboxInfo != nil {
		info := *s.sandboxInfo
		body["sandbox"] = map[string]any{
			"adapter": info.Adapter, "level": info.Level, "platform": info.Platform, "mode": info.Mode,
			"network": info.Network, "enforced": info.Enforced, "not_enforced": info.NotEnforced,
			"reason": info.Reason, "label": info.Label(),
		}
	}
	if s.workspaces == nil {
		s.writeJSON(w, http.StatusOK, body)
		return
	}
	list, err := s.workspaces.List()
	if err != nil {
		http.Error(w, "listing workspaces failed", http.StatusInternalServerError)
		return
	}
	body["workspaces"] = list
	s.writeJSON(w, http.StatusOK, body)
}

func (s *Server) handleWorkspaceAdd(w http.ResponseWriter, r *http.Request) {
	if s.workspaces == nil {
		http.Error(w, "workspaces not available", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		Name string `json:"name"`
		Path string `json:"path"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil || strings.TrimSpace(req.Path) == "" {
		http.Error(w, `body must be {"path": "<absolute folder>", "name": "<optional>"}`, http.StatusBadRequest)
		return
	}
	// A new folder agents may work in: its audit record first (D19; E3 round 2, R2-5).
	if !s.requireAudit(w, r, "workspace.add.intent", strings.TrimSpace(req.Name), map[string]any{"path": strings.TrimSpace(req.Path)}) {
		return
	}
	ws, err := s.workspaces.Add(strings.TrimSpace(req.Name), strings.TrimSpace(req.Path))
	if errors.Is(err, ErrWorkspaceInput) {
		s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if err != nil {
		http.Error(w, "adding the workspace failed", http.StatusInternalServerError)
		return
	}
	s.audit(principalID(r), "workspace.added", ws.Name, map[string]any{"path": ws.Path})
	s.writeJSON(w, http.StatusCreated, map[string]any{"workspace": ws})
}

func (s *Server) handleWorkspaceRemove(w http.ResponseWriter, r *http.Request) {
	if s.workspaces == nil {
		http.Error(w, "workspaces not available", http.StatusServiceUnavailable)
		return
	}
	name := r.PathValue("name")
	// Removing the entry forgets the folder, which the grants are found by.
	before, _ := s.workspaces.List()
	var err, cleanupErr error
	store, revocable := s.workspaces.(*revokingWorkspaces)
	if revocable {
		err, cleanupErr = store.removeAndRevoke(name)
	} else {
		err = s.workspaces.Remove(name)
	}
	switch {
	case errors.Is(err, ErrWorkspaceNotFound):
		http.Error(w, "workspace not found", http.StatusNotFound)
		return
	case errors.Is(err, ErrWorkspaceInput):
		s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	case err != nil:
		http.Error(w, "removing the workspace failed", http.StatusInternalServerError)
		return
	}
	ended, endErr := s.endWorkspaceGrants(before, name, principalID(r))
	cleanupErr = errors.Join(cleanupErr, endErr)
	detail := map[string]any{"grants_revoked": revocable && cleanupErr == nil, "autonomy_grants_ended": ended, "error": ""}
	if cleanupErr != nil {
		detail["error"] = cleanupErr.Error()
	}
	s.audit(principalID(r), "workspace.removed", name, detail)
	if cleanupErr != nil {
		s.writeJSON(w, http.StatusOK, map[string]any{
			"removed": true, "grants_revoked": false, "error": cleanupErr.Error(),
		})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// endWorkspaceGrants ends the L3 and L4 grants for work in the removed
// workspace's folder: a schedule keeps the folder it was approved for, and
// would go on working there. A folder that is another workspace too keeps
// its grants.
func (s *Server) endWorkspaceGrants(before []WorkspaceInfo, name, by string) (int, error) {
	if s.autonomy == nil {
		return 0, nil
	}
	i := slices.IndexFunc(before, func(ws WorkspaceInfo) bool { return ws.Name == name })
	if i < 0 {
		return 0, errors.New("the workspace's schedules couldn't be looked up; check them on the Automations page")
	}
	path := before[i].Path
	if slices.ContainsFunc(before, func(ws WorkspaceInfo) bool { return ws.Name != name && pathguard.SameFolder(ws.Path, path) }) {
		return 0, nil
	}
	return s.autonomy.RevokeWorkspace(func(dir string) bool { return pathguard.SameFolder(dir, path) }, by)
}
