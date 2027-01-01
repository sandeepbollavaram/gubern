package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/sandeepbollavaram/vortex/internal/gitops"
)

// The Git panel (owner's request, 2026-11-14): a workspace's branch, changed
// files, diffs and a commit, from the dashboard and the phone. A push
// leaves this machine, so it is an approval first (GitPusher), decided like
// any other: from the Inbox, the phone (with the fingerprint), or
// auto-approve.

// GitPusher opens a push approval and pushes once it is approved.
type GitPusher interface {
	RequestPush(ctx context.Context, dir, workspace, sessionID, requestedBy string) (approvalID string, err error)
}

// SetGitPusher wires push approvals; without it the panel can't push.
func (s *Server) SetGitPusher(p GitPusher) { s.gitPusher = p }

// gitDir resolves the workspace in the path to its folder.
func (s *Server) gitDir(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	if s.workspaces == nil {
		http.Error(w, "workspaces not available", http.StatusServiceUnavailable)
		return "", "", false
	}
	name := r.PathValue("name")
	dir, err := s.workspaces.Resolve(name)
	if err != nil || dir == "" {
		http.Error(w, "workspace not found", http.StatusNotFound)
		return "", "", false
	}
	return name, dir, true
}

func (s *Server) writeGitError(w http.ResponseWriter, err error) {
	status, reason := http.StatusBadGateway, "git-failed"
	switch {
	case errors.Is(err, gitops.ErrNotRepo):
		status, reason = http.StatusConflict, "not-a-repo"
	case errors.Is(err, gitops.ErrNoGit):
		status, reason = http.StatusServiceUnavailable, "no-git"
	case errors.Is(err, gitops.ErrNothing):
		status, reason = http.StatusConflict, "nothing-to-commit"
	case errors.Is(err, gitops.ErrMessage), errors.Is(err, gitops.ErrBadPath):
		status, reason = http.StatusBadRequest, "bad-request"
	case errors.Is(err, gitops.ErrNoRemote):
		status, reason = http.StatusConflict, "no-upstream"
	}
	s.writeJSON(w, status, map[string]string{"error": err.Error(), "reason": reason})
}

// handleGitStatus serves GET /api/workspaces/{name}/git.
func (s *Server) handleGitStatus(w http.ResponseWriter, r *http.Request) {
	name, dir, ok := s.gitDir(w, r)
	if !ok {
		return
	}
	st, err := gitops.Read(r.Context(), dir)
	if err != nil {
		s.writeGitError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"workspace": name, "status": st, "can_push": s.gitPusher != nil})
}

// handleGitDiff serves GET /api/workspaces/{name}/git/diff?file=.
func (s *Server) handleGitDiff(w http.ResponseWriter, r *http.Request) {
	_, dir, ok := s.gitDir(w, r)
	if !ok {
		return
	}
	d, err := gitops.Diff(r.Context(), dir, r.URL.Query().Get("file"))
	if err != nil && !errors.Is(err, gitops.ErrTooLarge) {
		s.writeGitError(w, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"diff": d, "truncated": errors.Is(err, gitops.ErrTooLarge)})
}

// handleGitCommit serves POST /api/workspaces/{name}/git/commit
// {"message":..., "files":[...]} (no files: everything changed).
func (s *Server) handleGitCommit(w http.ResponseWriter, r *http.Request) {
	name, dir, ok := s.gitDir(w, r)
	if !ok {
		return
	}
	var req struct {
		Message string   `json:"message"`
		Files   []string `json:"files,omitempty"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if !s.requireAudit(w, r, "workspace.git.commit.intent", name, map[string]any{"files": len(req.Files)}) {
		return
	}
	hash, err := gitops.Commit(r.Context(), dir, req.Message, req.Files)
	if err != nil {
		s.writeGitError(w, err)
		return
	}
	s.audit(principalID(r), "workspace.git.commit", name, map[string]any{"commit": hash, "files": len(req.Files), "device": deviceFrom(r.Context())})
	s.writeJSON(w, http.StatusCreated, map[string]any{"commit": hash})
}

// handleGitPush serves POST /api/workspaces/{name}/git/push: it opens a
// HIGH-risk approval in a session the caller owns; the push runs only once
// that is approved.
func (s *Server) handleGitPush(w http.ResponseWriter, r *http.Request) {
	name, dir, ok := s.gitDir(w, r)
	if !ok {
		return
	}
	if s.gitPusher == nil {
		http.Error(w, "pushing needs the approval service", http.StatusServiceUnavailable)
		return
	}
	st, err := gitops.Read(r.Context(), dir)
	if err != nil {
		s.writeGitError(w, err)
		return
	}
	if st.Upstream == "" {
		s.writeGitError(w, gitops.ErrNoRemote)
		return
	}
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	session := "git-push-" + strings.ToLower(hex.EncodeToString(b))
	s.recordOwner(r, resSession, session)
	id, err := s.gitPusher.RequestPush(r.Context(), dir, name, session, principalID(r))
	if err != nil {
		s.writeGitError(w, err)
		return
	}
	s.audit(principalID(r), "workspace.git.push_requested", name, map[string]any{"approval": id, "upstream": st.Upstream, "ahead": st.Ahead})
	s.writeJSON(w, http.StatusAccepted, map[string]any{"approval_id": id, "session_id": session})
}
