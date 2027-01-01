package api

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/identity"
	"github.com/sandeepbollavaram/vortex/internal/nodes"
	"github.com/sandeepbollavaram/vortex/internal/security"
)

// Execution nodes (E10 stage 1). Off unless nodes.enabled; then:
//
//   - the owner, at this computer, makes a one-time enrolment code, lists
//     nodes and revokes them;
//   - a node redeems the code (the code is the credential), then polls and
//     reports with its own key, which holds one scope, nodes:connect.
//
// Node traffic is accepted from this machine and private networks only.

// NodeHub is the part of nodes.Hub the API uses.
type NodeHub = *nodes.Hub

// nodePollHold is how long a poll waits for something to say.
const nodePollHold = 5 * time.Second

// SetNodeHub turns execution nodes on. Call it before serving.
func (s *Server) SetNodeHub(h NodeHub) {
	s.nodeHub = h
	s.nodeEnrollLimit = security.NewHTTPRateLimiter(security.HTTPRateLimiterConfig{RPM: 6, Burst: 5, Enabled: true})
}

// nodesOn writes the refusal when execution nodes are off.
func (s *Server) nodesOn(w http.ResponseWriter) bool {
	if s.nodeHub != nil {
		return true
	}
	s.writeJSON(w, http.StatusNotFound, map[string]string{"error": "execution nodes are off (nodes.enabled in the config)", "reason": "nodes-off"})
	return false
}

// privatePeer reports whether the caller is on this machine or a private
// network: the connection's own address, and no sign that a proxy relayed it
// from somewhere else (E10 review, E10-4). A forwarder that adds no header
// can't be seen.
func privatePeer(r *http.Request) bool {
	if relayed(r) {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	if i := strings.IndexByte(host, '%'); i >= 0 {
		host = host[:i]
	}
	ip := net.ParseIP(host)
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast())
}

// handleNodeCode serves POST /api/nodes/codes: a one-time code that enrols
// one node. Only the person at this computer.
func (s *Server) handleNodeCode(w http.ResponseWriter, r *http.Request) {
	if !s.nodesOn(w) {
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if err := nodes.ValidName(req.Name); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if s.atPC(r) != nil {
		s.deny(w, r, http.StatusForbidden, authz.SystemManage, "node-enroll-at-pc-only", principalID(r))
		return
	}
	// A code lets a machine in: its audit record first (D19).
	if !s.requireAudit(w, r, "node.code.intent", "node:"+req.Name, nil) {
		return
	}
	code, expires, err := s.nodeHub.NewCode(req.Name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	body := map[string]any{"code": code, "expires_at": expires, "name": req.Name}
	if s.mgmtTLS != nil {
		body["fingerprint"] = s.mgmtTLS.Fingerprint
	}
	s.audit(principalID(r), "node.code.create", "node:"+req.Name, nil)
	s.writeJSON(w, http.StatusCreated, body)
}

// handleNodeEnroll serves POST /api/nodes/enroll. It takes no credential:
// the one-time code is the credential. Rate limited per address; every bad
// code answers the same way.
func (s *Server) handleNodeEnroll(w http.ResponseWriter, r *http.Request) {
	if !s.nodesOn(w) {
		return
	}
	if !privatePeer(r) {
		http.Error(w, "nodes connect from this machine or a private network only", http.StatusForbidden)
		return
	}
	if s.nodeEnrollLimit != nil && !s.nodeEnrollLimit.Allow(clientIP(r)) {
		w.Header().Set("Retry-After", "60")
		s.writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many attempts; wait a minute"})
		return
	}
	if s.identity == nil || s.keys == nil {
		http.Error(w, "enrolment not available", http.StatusServiceUnavailable)
		return
	}
	var req nodes.EnrollRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if req.Version != nodes.ProtocolVersion {
		http.Error(w, nodes.ErrVersion.Error(), http.StatusBadRequest)
		return
	}
	// A new machine credential: its audit record first (D19). The code is
	// never recorded.
	if !s.requireAudit(w, r, "node.enroll.intent", "node", map[string]any{"from": clientIP(r)}) {
		return
	}
	name, err := s.nodeHub.RedeemCode(req.Code)
	if err != nil {
		s.audit("anonymous", "node.enroll.refused", "node", map[string]any{"from": clientIP(r)})
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid, used or expired code", "reason": "invalid-code"})
		return
	}
	node, secret, err := s.enrolNode(name)
	if err != nil {
		s.log.Error("node enrolment failed", "name", name, "err", err)
		http.Error(w, "enrolment failed", http.StatusInternalServerError)
		return
	}
	s.audit(node.PrincipalID, "node.enrolled", "node:"+node.ID, map[string]any{"name": node.Name, "from": clientIP(r)})
	s.writeJSON(w, http.StatusCreated, nodes.EnrollResponse{
		Version: nodes.ProtocolVersion, Cluster: s.nodeHub.Cluster(), NodeID: node.ID, Name: node.Name,
		Key: secret, GrantKey: hex.EncodeToString(s.nodeHub.PublicKey()),
	})
}

// enrolNode creates the node's service principal, holding nodes:connect and
// nothing else, its key, and its registry entry; all or none of them stay
// usable.
func (s *Server) enrolNode(name string) (nodes.Node, string, error) {
	id, err := nodes.NewNodeID()
	if err != nil {
		return nodes.Node{}, "", err
	}
	const by = "node-enrolment"
	p, err := s.identity.CreatePrincipal("", authz.Service, "node "+name, by)
	if err != nil {
		return nodes.Node{}, "", err
	}
	disable := func() { _ = s.identity.SetStatus(p.ID, "disabled", by) }
	if _, err := s.identity.AddGrant(p.ID, authz.NodesConnect, authz.AnyResource, by, nil); err != nil {
		disable()
		return nodes.Node{}, "", err
	}
	key, secret, err := s.keys.Issue(p.ID, "default", nil, "node "+name, 0)
	if err != nil {
		disable()
		return nodes.Node{}, "", err
	}
	if err := s.identity.BindCredential(key.ID, p.ID, by); err != nil {
		_ = s.keys.Revoke(key.ID)
		disable()
		return nodes.Node{}, "", err
	}
	n := nodes.Node{ID: id, Name: name, PrincipalID: p.ID, KeyID: key.ID}
	if err := s.nodeHub.Add(n); err != nil {
		_ = s.keys.Revoke(key.ID)
		disable()
		return nodes.Node{}, "", err
	}
	return n, secret, nil
}

// handleNodesList serves GET /api/nodes.
func (s *Server) handleNodesList(w http.ResponseWriter, _ *http.Request) {
	if !s.nodesOn(w) {
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"nodes": s.nodeHub.List()})
}

// handleNodeRevoke serves DELETE /api/nodes/{id}. Removing a machine only
// narrows what can happen, so it works from anywhere the scope is held and
// doesn't wait for the audit log.
func (s *Server) handleNodeRevoke(w http.ResponseWriter, r *http.Request) {
	if !s.nodesOn(w) {
		return
	}
	n, err := s.nodeHub.Find(r.PathValue("id"))
	if err != nil || n.ID != r.PathValue("id") {
		http.Error(w, "node not found", http.StatusNotFound)
		return
	}
	// Its credential and its identity first, whatever happens next: removing
	// a node never depends on the registry being writable.
	var failed []error
	if s.keys != nil {
		if err := s.keys.Revoke(n.KeyID); err != nil {
			failed = append(failed, fmt.Errorf("its key: %w", err))
		}
	}
	if s.identity != nil {
		if err := s.identity.SetStatus(n.PrincipalID, identity.StatusDisabled, principalID(r)); err != nil {
			failed = append(failed, fmt.Errorf("its identity: %w", err))
		}
	}
	if _, err := s.nodeHub.Revoke(n.ID); err != nil && !errors.Is(err, nodes.ErrUnknownNode) {
		failed = append(failed, fmt.Errorf("the node registry: %w", err))
	}
	detail := map[string]any{"name": n.Name}
	if len(failed) > 0 {
		err := errors.Join(failed...)
		detail["incomplete"] = err.Error()
		s.audit(principalID(r), "node.revoked", "node:"+n.ID, detail)
		s.log.Error("revoking a node was incomplete", "node", n.ID, "err", err)
		http.Error(w, "the node is cut off now, but not everything could be saved: "+err.Error(), http.StatusInternalServerError)
		return
	}
	s.audit(principalID(r), "node.revoked", "node:"+n.ID, detail)
	s.writeJSON(w, http.StatusOK, map[string]any{"revoked": n.ID})
}

// callingNode is the enrolled node making this request, or a refusal. The
// route already needs nodes:connect; the caller must also be a registered
// node, from a private address.
func (s *Server) callingNode(w http.ResponseWriter, r *http.Request) (nodes.Node, bool) {
	if !s.nodesOn(w) {
		return nodes.Node{}, false
	}
	if !privatePeer(r) {
		http.Error(w, "nodes connect from this machine or a private network only", http.StatusForbidden)
		return nodes.Node{}, false
	}
	n, ok := s.nodeHub.ByPrincipal(principalID(r))
	if !ok {
		s.deny(w, r, http.StatusForbidden, authz.NodesConnect, "not-a-node", principalID(r))
		return nodes.Node{}, false
	}
	return n, true
}

// handleNodePoll serves POST /api/node/poll.
func (s *Server) handleNodePoll(w http.ResponseWriter, r *http.Request) {
	n, ok := s.callingNode(w, r)
	if !ok {
		return
	}
	var req struct {
		Version int `json:"version"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil || req.Version != nodes.ProtocolVersion {
		http.Error(w, nodes.ErrVersion.Error(), http.StatusBadRequest)
		return
	}
	// A key or identity revoked while this poll is held must not be handed a
	// call. A lookup that fails (a busy or broken store) is not a revocation:
	// no call goes out, and the node asks again (E10R2-3).
	alive := func() nodes.Liveness {
		if s.keys != nil {
			if _, ok := s.keys.Lookup(n.KeyID); !ok {
				return nodes.Gone
			}
		}
		if s.identity != nil {
			p, err := s.identity.Principal(n.PrincipalID)
			switch {
			case errors.Is(err, identity.ErrNotFound):
				return nodes.Gone
			case err != nil:
				return nodes.Unknown
			case p.Status != identity.StatusActive:
				return nodes.Gone
			}
		}
		return nodes.Live
	}
	s.writeJSON(w, http.StatusOK, s.nodeHub.Poll(r.Context(), n.ID, nodePollHold, alive))
}

// handleNodeResult serves POST /api/node/result.
func (s *Server) handleNodeResult(w http.ResponseWriter, r *http.Request) {
	n, ok := s.callingNode(w, r)
	if !ok {
		return
	}
	var req struct {
		Version int          `json:"version"`
		GrantID string       `json:"grant_id"`
		Result  nodes.Result `json:"result"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil || req.Version != nodes.ProtocolVersion {
		http.Error(w, "invalid result", http.StatusBadRequest)
		return
	}
	if err := s.nodeHub.Complete(n.ID, req.GrantID, req.Result); err != nil {
		if errors.Is(err, nodes.ErrNoCall) {
			// The command may well have run (stopped or given up meanwhile):
			// its late outcome is recorded all the same.
			s.audit(n.PrincipalID, "node.call.result.orphan", "node:"+n.ID,
				map[string]any{"grant": req.GrantID, "status": req.Result.Status, "exit_code": req.Result.ExitCode})
		}
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	// The outcome's record; the intent was written before the approved call
	// was dispatched. The command and its output are never recorded.
	s.audit(n.PrincipalID, "node.call.result", "node:"+n.ID, map[string]any{"grant": req.GrantID, "status": req.Result.Status, "exit_code": req.Result.ExitCode})
	s.writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
