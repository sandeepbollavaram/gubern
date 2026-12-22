package api

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/pcfiles"
)

// PCFiles is this computer's files for the owner's devices (D-FILES1;
// package pcfiles).
type PCFiles interface {
	Get() pcfiles.Policy
	Set(mode pcfiles.Mode, principal, via string) (pcfiles.Policy, error)
	Roots() ([]pcfiles.Root, error)
	List(dir string) ([]pcfiles.Entry, string, error)
	OpenFile(path string) (*os.File, fs.FileInfo, error)
	WriteFile(path string, r io.Reader, overwrite bool) (int64, string, error)
	Mkdir(path string) (string, error)
	Rename(from, to string) (string, string, error)
	Delete(path string) (string, error)
	Search(root, q string, content bool, lim pcfiles.SearchLimits) ([]pcfiles.Hit, bool, error)
	WorkFolder(path string) (string, error)
}

// SetPCFiles wires the PC files switch and operations behind /api/files.
func (s *Server) SetPCFiles(f PCFiles) { s.pcFiles = f }

type pcFilesView struct {
	pcfiles.Policy
	Available bool `json:"available"`
}

func (s *Server) pcFilesView() pcFilesView {
	if s.pcFiles == nil {
		return pcFilesView{Policy: pcfiles.Policy{Mode: pcfiles.Off}}
	}
	return pcFilesView{Policy: s.pcFiles.Get(), Available: true}
}

// writeFilesError maps a pcfiles error to a status and a reason clients
// show in words.
func (s *Server) writeFilesError(w http.ResponseWriter, r *http.Request, op, path string, err error) {
	status, reason := http.StatusInternalServerError, "error"
	switch {
	case errors.Is(err, pcfiles.ErrOff):
		status, reason = http.StatusConflict, "files-off"
	case errors.Is(err, pcfiles.ErrReadOnly):
		status, reason = http.StatusForbidden, "files-read-only"
	case errors.Is(err, pcfiles.ErrProtected):
		status, reason = http.StatusForbidden, "protected"
		s.audit(principalID(r), "files.refused", "file:"+path, map[string]any{"op": op, "reason": reason, "device": deviceFrom(r.Context())})
	case errors.Is(err, pcfiles.ErrPath):
		status, reason = http.StatusBadRequest, "bad-path"
	case errors.Is(err, pcfiles.ErrNotFound):
		status, reason = http.StatusNotFound, "not-found"
	case errors.Is(err, pcfiles.ErrExists):
		status, reason = http.StatusConflict, "exists"
	case errors.Is(err, pcfiles.ErrTooLarge):
		status, reason = http.StatusRequestEntityTooLarge, "too-large"
	case errors.Is(err, pcfiles.ErrNotEmpty):
		status, reason = http.StatusConflict, "not-empty"
	case errors.Is(err, pcfiles.ErrIsDir):
		status, reason = http.StatusBadRequest, "is-folder"
	case errors.Is(err, pcfiles.ErrNotDir):
		status, reason = http.StatusBadRequest, "not-folder"
	default:
		s.log.Warn("pc files operation failed", "op", op, "err", err)
	}
	s.writeJSON(w, status, map[string]string{"error": err.Error(), "reason": reason})
}

func (s *Server) filesReady(w http.ResponseWriter) bool {
	if s.pcFiles == nil {
		http.Error(w, "PC files are not available on this server", http.StatusServiceUnavailable)
		return false
	}
	return true
}

// filesAudit records one operation: who, from which device, what.
func (s *Server) filesAudit(r *http.Request, action, path string, detail map[string]any) {
	if detail == nil {
		detail = map[string]any{}
	}
	detail["device"] = deviceFrom(r.Context())
	s.audit(principalID(r), action, "file:"+path, detail)
}

// handleFilesAccessGet serves GET /api/files/access.
func (s *Server) handleFilesAccessGet(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, s.pcFilesView())
}

var filesChannels = map[string]bool{"api": true, "dashboard": true, "cli": true, "tui": true}

// handleFilesAccessSet serves PUT /api/files/access {"mode":"off|read|write"}.
// On (read or write) only at the PC: a person's own credential with
// system:manage, never a paired device. Off from anywhere with files:read,
// the phone included. Audited.
func (s *Server) handleFilesAccessSet(w http.ResponseWriter, r *http.Request) {
	if !s.filesReady(w) {
		return
	}
	var req struct {
		Mode pcfiles.Mode `json:"mode"`
		Via  string       `json:"via,omitempty"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil || !req.Mode.Valid() {
		http.Error(w, `body must be {"mode":"off"|"read"|"write"}`, http.StatusBadRequest)
		return
	}
	via := req.Via
	if via == "" {
		via = "api"
	}
	if !filesChannels[via] {
		http.Error(w, "via must be one of api, dashboard, cli, tui", http.StatusBadRequest)
		return
	}
	dev := deviceFrom(r.Context())
	if dev != "" {
		via = "mobile"
	}
	who := principalID(r)
	if req.Mode != pcfiles.Off {
		// On only at the PC (D-FILES1): the dashboard's session on this
		// machine (E3 review F4). Turning it off is allowed from anywhere.
		if dev != "" || s.atPC(r) != nil {
			s.deny(w, r, http.StatusForbidden, authz.FilesRead, "files-on-at-pc-only", who)
			return
		}
		sub := subjectFrom(r.Context())
		if sub == nil || sub.Kind != authz.Person || !s.holds(r, authz.SystemManage) {
			s.deny(w, r, http.StatusForbidden, authz.SystemManage, "files-need-the-owner", who)
			return
		}
	}
	// Turning access on widens what devices can do, so it fails closed
	// without an audit record (D19); turning it off never waits on the audit.
	if req.Mode != pcfiles.Off && !s.requireAudit(w, r, "files.access.intent", "policy:pc-files", map[string]any{"mode": string(req.Mode), "via": via}) {
		return
	}
	p, err := s.pcFiles.Set(req.Mode, who, via)
	if err != nil {
		s.log.Error("pc files switch failed", "err", err)
		http.Error(w, "could not change PC file access", http.StatusInternalServerError)
		return
	}
	s.audit(who, "files.access_"+string(p.Mode), "policy:pc-files", map[string]any{"via": via, "device": dev})
	s.log.Warn("PC file access changed", "mode", p.Mode, "by", who, "via", via)
	s.writeJSON(w, http.StatusOK, pcFilesView{Policy: p, Available: true})
}

// handleFilesRoots serves GET /api/files/roots.
func (s *Server) handleFilesRoots(w http.ResponseWriter, r *http.Request) {
	if !s.filesReady(w) {
		return
	}
	roots, err := s.pcFiles.Roots()
	if err != nil {
		s.writeFilesError(w, r, "roots", "", err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"roots": roots, "access": s.pcFilesView()})
}

// handleFilesList serves GET /api/files/list?path=.
func (s *Server) handleFilesList(w http.ResponseWriter, r *http.Request) {
	if !s.filesReady(w) {
		return
	}
	path := r.URL.Query().Get("path")
	entries, clean, err := s.pcFiles.List(path)
	if err != nil {
		s.writeFilesError(w, r, "list", path, err)
		return
	}
	s.filesAudit(r, "files.list", clean, map[string]any{"entries": len(entries)})
	s.writeJSON(w, http.StatusOK, map[string]any{"path": clean, "entries": entries})
}

// handleFilesRead serves GET /api/files/content?path=: the bytes, always as
// an attachment of type application/octet-stream with nosniff and a
// sandbox CSP, so a file from disk (an .html or .svg) can never run as a
// page on the management API's origin. Clients render previews themselves.
func (s *Server) handleFilesRead(w http.ResponseWriter, r *http.Request) {
	if !s.filesReady(w) {
		return
	}
	path := r.URL.Query().Get("path")
	f, st, err := s.pcFiles.OpenFile(path)
	if err != nil {
		s.writeFilesError(w, r, "read", path, err)
		return
	}
	defer func() { _ = f.Close() }()
	s.filesAudit(r, "files.read", path, map[string]any{"bytes": st.Size()})
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	h.Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(st.Name()))
	h.Set("Content-Length", strconv.FormatInt(st.Size(), 10))
	h.Set("Last-Modified", st.ModTime().UTC().Format(http.TimeFormat))
	h.Set("Cache-Control", "no-store")
	allowLongResponse(w)
	_, _ = io.Copy(w, f)
}

// handleFilesWrite serves PUT /api/files/content?path=&overwrite=1 with the
// file's bytes as the body (at most pcfiles.MaxWrite).
func (s *Server) handleFilesWrite(w http.ResponseWriter, r *http.Request) {
	if !s.filesReady(w) {
		return
	}
	q := r.URL.Query()
	path := q.Get("path")
	overwrite := q.Get("overwrite") == "1" || q.Get("overwrite") == "true"
	allowLongResponse(w)
	if !s.requireAudit(w, r, "files.write.intent", "file:"+path, map[string]any{"overwrite": overwrite}) {
		return
	}
	n, clean, err := s.pcFiles.WriteFile(path, http.MaxBytesReader(w, r.Body, pcfiles.MaxWrite+1), overwrite)
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			err = pcfiles.ErrTooLarge
		}
		s.writeFilesError(w, r, "write", path, err)
		return
	}
	s.filesAudit(r, "files.write", clean, map[string]any{"bytes": n, "overwrite": overwrite})
	s.writeJSON(w, http.StatusOK, map[string]any{"path": clean, "bytes": n, "at": time.Now().UTC()})
}

// handleFilesSearch serves GET /api/files/search?path=&q=&content=1: names
// (and, with content=1, text contents) under path, within the default
// limits; "partial" says a limit cut it short.
func (s *Server) handleFilesSearch(w http.ResponseWriter, r *http.Request) {
	if !s.filesReady(w) {
		return
	}
	qs := r.URL.Query()
	path, q := qs.Get("path"), qs.Get("q")
	content := qs.Get("content") == "1" || qs.Get("content") == "true"
	if len([]rune(q)) < 2 {
		http.Error(w, "q needs at least 2 characters", http.StatusBadRequest)
		return
	}
	hits, partial, err := s.pcFiles.Search(path, q, content, pcfiles.DefaultSearchLimits)
	if err != nil {
		s.writeFilesError(w, r, "search", path, err)
		return
	}
	if hits == nil {
		hits = []pcfiles.Hit{}
	}
	s.filesAudit(r, "files.search", path, map[string]any{"q": q, "content": content, "hits": len(hits)})
	s.writeJSON(w, http.StatusOK, map[string]any{"hits": hits, "partial": partial})
}

// handleFilesWorkspace serves POST /api/files/workspace {"path":...}: "work
// here with an agent". The folder becomes a workspace (or the existing one
// for it is reused), so an Agent-mode chat can run there, sandboxed to it.
// Only while PC files are read-and-write, and never a protected folder.
func (s *Server) handleFilesWorkspace(w http.ResponseWriter, r *http.Request) {
	if !s.filesReady(w) {
		return
	}
	if s.workspaces == nil {
		http.Error(w, "workspaces not available", http.StatusServiceUnavailable)
		return
	}
	var req struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	dir, err := s.pcFiles.WorkFolder(req.Path)
	if err != nil {
		s.writeFilesError(w, r, "workspace", req.Path, err)
		return
	}
	if list, err := s.workspaces.List(); err == nil {
		for _, ws := range list {
			if strings.EqualFold(filepath.Clean(ws.Path), dir) {
				s.writeJSON(w, http.StatusOK, map[string]any{"workspace": ws})
				return
			}
		}
	}
	// Adding an agent workspace widens where agents may work: its intent is
	// recorded first, as for POST /api/workspaces (R2-5; round 3, R3-5).
	if !s.requireAudit(w, r, "workspace.add.intent", "workspace:"+dir, map[string]any{"via": "files"}) {
		return
	}
	ws, err := s.workspaces.Add("", dir)
	if errors.Is(err, ErrWorkspaceInput) {
		s.writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if err != nil {
		http.Error(w, "adding the workspace failed", http.StatusInternalServerError)
		return
	}
	s.filesAudit(r, "workspace.added", dir, map[string]any{"workspace": ws.Name, "via": "files"})
	s.writeJSON(w, http.StatusCreated, map[string]any{"workspace": ws})
}

// handleFilesDelete serves DELETE /api/files/content?path= (a file, or an
// empty folder).
func (s *Server) handleFilesDelete(w http.ResponseWriter, r *http.Request) {
	if !s.filesReady(w) {
		return
	}
	path := r.URL.Query().Get("path")
	if !s.requireAudit(w, r, "files.delete.intent", "file:"+path, nil) {
		return
	}
	clean, err := s.pcFiles.Delete(path)
	if err != nil {
		s.writeFilesError(w, r, "delete", path, err)
		return
	}
	s.filesAudit(r, "files.delete", clean, nil)
	s.writeJSON(w, http.StatusOK, map[string]any{"path": clean})
}

// handleFilesMkdir serves POST /api/files/mkdir {"path":...}.
func (s *Server) handleFilesMkdir(w http.ResponseWriter, r *http.Request) {
	if !s.filesReady(w) {
		return
	}
	var req struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if !s.requireAudit(w, r, "files.mkdir.intent", "file:"+req.Path, nil) {
		return
	}
	clean, err := s.pcFiles.Mkdir(req.Path)
	if err != nil {
		s.writeFilesError(w, r, "mkdir", req.Path, err)
		return
	}
	s.filesAudit(r, "files.mkdir", clean, nil)
	s.writeJSON(w, http.StatusCreated, map[string]any{"path": clean})
}

// handleFilesRename serves POST /api/files/rename {"from":...,"to":...}.
func (s *Server) handleFilesRename(w http.ResponseWriter, r *http.Request) {
	if !s.filesReady(w) {
		return
	}
	var req struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if !s.requireAudit(w, r, "files.rename.intent", "file:"+req.From, map[string]any{"to": req.To}) {
		return
	}
	from, to, err := s.pcFiles.Rename(req.From, req.To)
	if err != nil {
		s.writeFilesError(w, r, "rename", req.From, err)
		return
	}
	s.filesAudit(r, "files.rename", from, map[string]any{"to": to})
	s.writeJSON(w, http.StatusOK, map[string]any{"from": from, "to": to})
}
