package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/auth"
	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/identity"
)

// Authorization (milestone A, design: docs/design/identity-authorization.md).
//
// Every protected route is registered through Server.route with a scope from
// routeScopes, the single registry. A request is authenticated (API key),
// resolved to a principal through the identity store, and checked against
// that principal's live grants with authz.Decide before the handler runs.
// Handlers that touch a session, job or report then check the resource
// boundary through canAccess / requireAccess / claimSession. Anything not
// explicitly allowed is denied, including a route without a rule and a server
// without an auth layer.

// routeScopes maps each protected route pattern to the scope it requires.
// A route registered without an entry panics at construction; a test checks
// the table has no stale entries.
var routeScopes = map[string]authz.Scope{
	// Authentication only: any active principal may ask who it is.
	"GET /api/me": scopeAuthenticated,
	// Browser sessions: opened with an API key, closed by whoever holds one.
	"POST /api/session":         scopeAuthenticated,
	"DELETE /api/session":       scopeAuthenticated,
	"POST /api/session/step-up": scopeAuthenticated,

	"POST /internal/reload":   authz.SystemManage,
	"POST /internal/shutdown": authz.SystemManage,
	"GET /metrics":            authz.SystemRead,
	"GET /api/status":         authz.SystemRead,
	"GET /api/routes":         authz.SystemRead,
	"GET /api/plugins":        authz.SystemRead,
	"GET /api/secrets/status": authz.SecurityRead,
	"GET /api/audit":          authz.AuditRead,
	"POST /api/audit/verify":  authz.AuditRead,

	"GET /api/keys":         authz.IdentityManage,
	"POST /api/keys":        authz.IdentityManage,
	"DELETE /api/keys/{id}": authz.IdentityManage,

	"GET /api/namespaces":            authz.WorkspacesManage,
	"POST /api/namespaces":           authz.WorkspacesManage,
	"DELETE /api/namespaces/{id}":    authz.WorkspacesManage,
	"GET /api/namespaces/{id}/stats": authz.WorkspacesManage,

	"GET /api/ai/cost":                 authz.SystemRead,
	"GET /api/ai/cost/history":         authz.SystemRead,
	"GET /api/keys/status":             authz.SystemRead,
	"GET /api/healing/status":          authz.SystemRead,
	"GET /api/healing/events":          authz.SystemRead,
	"GET /api/logs":                    authz.SecurityRead,
	"GET /api/research/reports":        authz.RunsRead,
	"GET /api/research/reports/{name}": authz.RunsRead,
	"GET /api/devops/servers":          authz.DevopsRead,
	"POST /api/devops/command":         authz.DevopsRun,
	"POST /api/pipeline/analyze":       authz.RunsWrite,
	"POST /api/orchestrate":            authz.RunsWrite,

	"GET /api/orchestration/runs":            authz.RunsRead,
	"GET /api/orchestration/runs/{id}/tasks": authz.RunsRead,

	"POST /api/agents/submit":            authz.AgentsRun,
	"GET /api/agents/status":             authz.AgentsRead,
	"GET /api/agents/catalog":            authz.AgentsRead,
	"POST /api/agents/approve":           authz.ApprovalsDecide,
	"GET /api/agents/pending":            authz.ApprovalsRead,
	"GET /api/attention":                 authz.ApprovalsRead,
	"GET /api/agents/history":            authz.SessionsRead,
	"GET /api/agents/history/{id}":       authz.SessionsRead,
	"GET /api/team/agents":               authz.AgentsRead,
	"GET /api/team/status":               authz.AgentsRead,
	"GET /api/agents/team/status":        authz.AgentsRead,
	"GET /api/agents/comms":              authz.SessionsRead,
	"GET /api/agents/comms/stream":       authz.SessionsRead,
	"GET /api/agents/team/{id}/messages": authz.SessionsRead,
	"POST /api/agents/{id}/chat":         authz.AgentsRun,

	"POST /api/pairing":                                authz.DevicesManage,
	"POST /api/stepup/challenge":                       authz.ApprovalsDecide,
	"GET /api/devices":                                 authz.DevicesRead,
	"GET /api/workspaces":                              authz.AgentsRead,
	"POST /api/workspaces":                             authz.WorkspacesManage,
	"DELETE /api/workspaces/{name}":                    authz.WorkspacesManage,
	"GET /api/mcp/connectors":                          authz.AgentsRead,
	"POST /api/mcp/connectors":                         authz.SystemManage,
	"GET /api/mcp/connectors/{id}":                     authz.AgentsRead,
	"PATCH /api/mcp/connectors/{id}":                   authz.SystemManage,
	"DELETE /api/mcp/connectors/{id}":                  authz.SystemManage,
	"POST /api/mcp/connectors/{id}/enable":             authz.SystemManage,
	"POST /api/mcp/connectors/{id}/disable":            authz.SystemManage,
	"POST /api/mcp/connectors/{id}/reconnect":          authz.SystemManage,
	"PUT /api/mcp/connectors/{id}/tools/{tool}/policy": authz.SystemManage,
	"PUT /api/mcp/connectors/{id}/secrets/{name}":      authz.SystemManage,
	"GET /api/skills":                                  authz.AgentsRead,
	"GET /api/skills/{name}":                           authz.AgentsRead,
	"POST /api/skills/install":                         authz.SystemManage,
	"POST /api/skills/{name}/enable":                   authz.SystemManage,
	"POST /api/skills/{name}/disable":                  authz.SystemManage,
	"DELETE /api/devices/{id}":                         authz.DevicesManage,
	// Execution nodes (E10), off unless nodes.enabled.
	"GET /api/nodes":                             authz.SystemRead,
	"POST /api/nodes/codes":                      authz.SystemManage,
	"DELETE /api/nodes/{id}":                     authz.SystemManage,
	"POST /api/node/poll":                        authz.NodesConnect,
	"POST /api/node/result":                      authz.NodesConnect,
	"POST /api/devices/{id}/rotate":              authz.DevicesManage,
	"GET /api/links":                             authz.DevicesRead,
	"DELETE /api/links/{provider}/{subject}":     authz.DevicesManage,
	"GET /api/runs":                              authz.SessionsRead,
	"GET /api/runs/{id}":                         authz.SessionsRead,
	"GET /api/runs/{id}/events":                  authz.SessionsRead,
	"GET /api/runs/{id}/children":                authz.SessionsRead,
	"GET /api/runs/{id}/tree":                    authz.SessionsRead,
	"GET /api/autonomy":                          authz.SessionsRead,
	"GET /api/maintenance/audit-key":             authz.SystemManage,
	"POST /api/maintenance/audit-key":            authz.SystemManage,
	"GET /api/presence":                          authz.SystemManage,
	"GET /api/browser/sessions":                  authz.RunsRead,
	"GET /api/browser/sessions/{id}":             authz.RunsRead,
	"GET /api/browser/sessions/{id}/view":        authz.RunsRead,
	"POST /api/browser/sessions/{id}/close":      authz.RunsWrite,
	"POST /api/presence/enroll":                  authz.SystemManage,
	"GET /api/presence/requests/{id}":            authz.SystemManage,
	"POST /api/presence/credentials/{id}/revoke": authz.SystemManage,
	"PUT /api/autonomy":                          authz.AgentsRun,
	"GET /api/autonomy/grants":                   authz.AgentsRun,
	"POST /api/autonomy/grants":                  authz.AgentsRun,
	"DELETE /api/autonomy/grants/{id}":           authz.AgentsRun,
	"POST /api/autonomy/grants/{id}/renew":       authz.AgentsRun,
	"POST /api/runs/{id}/cancel":                 authz.AgentsRun,
	"POST /api/runs/{id}/resume":                 authz.AgentsRun,
	"GET /api/runs/{id}/changes":                 authz.SessionsRead,
	"GET /api/runs/{id}/changes/{step}":          authz.SessionsRead,
	"POST /api/runs/{id}/restore":                authz.AgentsRun,
	"GET /api/activity":                          authz.SessionsRead,
	"GET /api/approvals":                         authz.ApprovalsRead,
	"GET /api/approvals/{id}":                    authz.ApprovalsRead,
	"POST /api/approvals/{id}/decision":          authz.ApprovalsDecide,
	"GET /api/approvals/auto":                    authz.ApprovalsRead,
	"GET /api/maintenance/config":                authz.SystemManage,
	"POST /api/maintenance/config":               authz.SystemManage,
	"GET /api/emergency-stop":                    authz.ApprovalsRead,
	"POST /api/emergency-stop":                   authz.ApprovalsDecide,
	"POST /api/emergency-stop/release":           authz.SystemManage,
	"PUT /api/approvals/auto":                    authz.ApprovalsDecide,
	"GET /api/files/access":                      authz.FilesRead,
	"PUT /api/files/access":                      authz.FilesRead,
	"GET /api/files/roots":                       authz.FilesRead,
	"GET /api/files/list":                        authz.FilesRead,
	"GET /api/files/content":                     authz.FilesRead,
	"PUT /api/files/content":                     authz.FilesWrite,
	"DELETE /api/files/content":                  authz.FilesWrite,
	"POST /api/files/mkdir":                      authz.FilesWrite,
	"POST /api/files/rename":                     authz.FilesWrite,
	"GET /api/files/search":                      authz.FilesRead,
	"POST /api/files/workspace":                  authz.FilesWrite,
	"GET /api/workspaces/{name}/git":             authz.AgentsRead,
	"GET /api/workspaces/{name}/git/diff":        authz.AgentsRead,
	"POST /api/workspaces/{name}/git/commit":     authz.AgentsRun,
	"POST /api/workspaces/{name}/git/push":       authz.AgentsRun,
	"GET /api/workspaces/{name}/diagnostics":     authz.AgentsRead,
	"GET /api/workspaces/{name}/symbol":          authz.AgentsRead,
	"GET /api/models":                            authz.AgentsRead,
	"POST /api/models/probe":                     authz.SystemManage,
	"POST /api/models/evaluate":                  authz.SystemManage,
	"PUT /api/models/roles":                      authz.SystemManage,
	"PUT /api/models/offline":                    authz.SystemManage,
	"GET /api/models/local":                      authz.AgentsRead,
	"POST /api/models/local/pull":                authz.SystemManage,
	"POST /api/models/local/remove":              authz.SystemManage,
	"GET /api/models/hardware":                   authz.AgentsRead,
	"GET /api/search":                            authz.SessionsRead,
	"GET /api/checkpoints":                       authz.ApprovalsRead,
	"POST /api/checkpoints/{id}/approve":         authz.ApprovalsDecide,
	"POST /api/checkpoints/{id}/reject":          authz.ApprovalsDecide,
	"POST /api/checkpoints/{id}/edit":            authz.ApprovalsDecide,

	"POST /api/forge/build":      authz.RunsWrite,
	"GET /api/forge/status/{id}": authz.RunsRead,
	"GET /api/forge/jobs":        authz.RunsRead,
	"POST /api/notify":           authz.NotifySend,
	"GET /v1/models":             authz.ModelsUse,
	"POST /v1/chat/completions":  authz.ModelsUse,
	"POST /v1/responses":         authz.ModelsUse,
}

// scopeAuthenticated marks a route that needs an authenticated, active
// principal and no particular scope (GET /api/me only).
const scopeAuthenticated authz.Scope = ""

// publicRoutes are the only handlers registered outside route(), with the
// reason each needs no credential: public health and the dashboard shell,
// or endpoints that verify the caller themselves. TestEveryProtectedRouteHasARule
// holds every other registration to routeScopes, and the OpenAPI document
// (docs/openapi.yaml, TestOpenAPI_MatchesRoutes) is generated from both.
var publicRoutes = map[string]string{
	"GET /health":              "liveness; no data",
	"GET /ready":               "readiness; no data",
	"GET /dashboard/":          "the dashboard's static files; every API call it makes is authorized",
	"/webhook/":                "proxy webhooks; each route verifies its own signature",
	"/studio/":                 "Studio (opt-in); its handlers authorize each request",
	"/a2a/":                    "agent-to-agent; verifies the calling agent itself",
	"POST /api/pairing/redeem": "redeems a one-time pairing code; the code is the credential",
	"POST /api/nodes/enroll":   "an execution node redeems a one-time code made at the PC; the code is the credential (404 while nodes are off)",
	// Self-verifying: cluster.ApplyHandler checks an HMAC keyed by the
	// cluster secret; on a single node the route answers 404.
	"POST /internal/cluster/apply": "cluster replication; HMAC keyed by the cluster secret",
	// Self-verifying (E6): a webhook automation's trigger checks the grant's
	// own token in constant time against its stored hash, starts only the
	// task a person already approved inside its envelope, at most once a
	// minute, and never passes the body to the model.
	"POST /api/autonomy/hooks/{grant}": "an L4 automation's trigger; the grant's own token",
}

// loopbackRoutes are the routes a trusted loopback caller may use without a
// credential: exactly the ones loopback trust reached before milestone A
// (control-plane reads and reload/stop, design §6). Trust is per route, not
// per scope, so a route sharing one of these scopes (e.g. /api/logs) does not
// widen it.
var loopbackRoutes = map[string]bool{
	"POST /internal/reload": true, "POST /internal/shutdown": true, "GET /metrics": true,
	"GET /api/status": true, "GET /api/routes": true, "GET /api/plugins": true, "GET /api/secrets/status": true,
	"GET /api/audit": true, "POST /api/audit/verify": true,
}

// loopbackScopes are the scopes of the loopback principal: those the
// loopbackRoutes need.
var loopbackScopes = []authz.Scope{authz.SystemRead, authz.SystemManage, authz.AuditRead, authz.SecurityRead}

func loopbackSubject() *authz.Subject {
	sub := &authz.Subject{ID: identity.LoopbackID, Kind: authz.Service, Active: true}
	for _, sc := range loopbackScopes {
		sub.Grants = append(sub.Grants, authz.Grant{Scope: sc, Resource: authz.AnyResource})
	}
	return sub
}

// unitTestNoAuth lets this package's own unit tests build servers without an
// auth layer, as they did before milestone A, to test handler behaviour. It is
// unexported, has no setter, and is assigned only in a _test.go file, so no
// production binary can turn it on; a production server without an auth layer
// answers 503 on every protected route.
var unitTestNoAuth bool

type subjectCtxKey struct{}

type deviceCtxKey struct{}

func withDevice(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, deviceCtxKey{}, id)
}

// deviceFrom returns the paired device whose credential authenticated the
// request ("" for any other credential).
func deviceFrom(ctx context.Context) string {
	id, _ := ctx.Value(deviceCtxKey{}).(string)
	return id
}

func withSubject(ctx context.Context, sub *authz.Subject) context.Context {
	return context.WithValue(ctx, subjectCtxKey{}, sub)
}

// subjectFrom returns the authorized principal of the request, or nil.
func subjectFrom(ctx context.Context) *authz.Subject {
	sub, _ := ctx.Value(subjectCtxKey{}).(*authz.Subject)
	return sub
}

// SetIdentity wires the identity store that maps credentials to principals
// and holds grants and resource ownership.
func (s *Server) SetIdentity(st *identity.Store) { s.identity = st }

// route registers h at pattern behind the authorization rule for pattern.
func (s *Server) route(mux *http.ServeMux, pattern string, h http.Handler) {
	scope, ok := routeScopes[pattern]
	if !ok {
		panic("api: route " + pattern + " has no authorization rule in routeScopes")
	}
	s.registeredRoutes = append(s.registeredRoutes, pattern)
	mux.Handle(pattern, s.authorizeWith(scope, loopbackRoutes[pattern], h))
}

// authorizeWith is the single enforcement point for protected routes.
// allowLoopback lets a trusted loopback caller without a credential act as
// the loopback principal (only the loopbackRoutes and nothing else).
func (s *Server) authorizeWith(scope authz.Scope, allowLoopback bool, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.authMW == nil {
			if unitTestNoAuth {
				h.ServeHTTP(w, r)
				return
			}
			s.deny(w, r, http.StatusServiceUnavailable, scope, "auth-not-configured", "")
			return
		}
		// A browser session stands in for its API key when no credential is
		// in the headers. An invalid or expired cookie counts as no credential.
		sessionUser, viaSession := auth.User{}, false
		if !hasHeaderCredential(r) {
			sessionUser, viaSession = s.sessionUser(r)
		}
		if allowLoopback && s.trustLoopback && !hasHeaderCredential(r) && !viaSession && loopbackTrusted(r) {
			h.ServeHTTP(w, r.WithContext(withSubject(r.Context(), loopbackSubject())))
			return
		}
		authenticated := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sub, deviceID, status, reason := s.resolveSubject(r)
			if sub == nil {
				s.deny(w, r, status, scope, reason, "")
				return
			}
			if deviceID != "" {
				r = r.WithContext(withDevice(r.Context(), deviceID))
			}
			// A machine's credential (an execution node's) does its own
			// protocol and nothing else: not even the routes any signed-in
			// principal may call, such as starting a dashboard session.
			if machineSubject(sub) && !authz.MachineOnly(scope) {
				s.deny(w, r, http.StatusForbidden, scope, "machine-credential", sub.ID)
				return
			}
			if scope == scopeAuthenticated {
				s.keyLimit(h).ServeHTTP(w, r.WithContext(withSubject(r.Context(), sub)))
				return
			}
			if d := authz.Decide(sub, scope, nil, time.Now()); !d.Allow {
				s.deny(w, r, http.StatusForbidden, scope, d.Reason, sub.ID)
				return
			}
			s.keyLimit(h).ServeHTTP(w, r.WithContext(withSubject(r.Context(), sub)))
		})
		if viaSession {
			if !sessionWriteAllowed(r) {
				s.deny(w, r, http.StatusForbidden, scope, "cross-site-request", sessionUser.ID)
				return
			}
			authenticated.ServeHTTP(w, r.WithContext(auth.WithUser(r.Context(), sessionUser)))
			return
		}
		s.authMW(authenticated).ServeHTTP(w, r)
	})
}

// machineSubject reports a machine's identity: a principal holding a
// machine-only scope.
func machineSubject(sub *authz.Subject) bool {
	if sub.Kind != authz.Service {
		return false // a stray grant never turns a person into a machine
	}
	for _, g := range sub.Grants {
		if authz.MachineOnly(g.Scope) {
			return true
		}
	}
	return false
}

// hasHeaderCredential reports whether the request presents a credential in
// its headers. A loopback caller that presents one is authenticated as that
// credential's principal, not as the loopback principal.
func hasHeaderCredential(r *http.Request) bool {
	return r.Header.Get("Authorization") != "" || r.Header.Get("X-API-Key") != ""
}

// resolveSubject maps the authenticated credential to its principal and live
// grants. Only the credential decides the principal; no header, query or body
// field is consulted.
func (s *Server) resolveSubject(r *http.Request) (*authz.Subject, string, int, string) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		return nil, "", http.StatusUnauthorized, authz.ReasonUnauthenticated
	}
	if s.identity == nil {
		return nil, "", http.StatusServiceUnavailable, "identity-not-configured"
	}
	if user.KeyID == "" {
		return nil, "", http.StatusUnauthorized, "unbound-credential"
	}
	ci, err := s.identity.Credential(user.KeyID)
	if errors.Is(err, identity.ErrNotFound) {
		return nil, "", http.StatusUnauthorized, "unbound-credential"
	}
	if err != nil {
		s.log.Error("resolving principal failed", "key_id", user.KeyID, "err", err)
		return nil, "", http.StatusServiceUnavailable, "identity-unavailable"
	}
	if ci.DeviceID != "" {
		// A paired device's credential stops with the device.
		d, derr := s.identity.Device(ci.DeviceID)
		if derr != nil || d.RevokedAt != nil {
			return nil, "", http.StatusUnauthorized, "device-revoked"
		}
		s.touchDevice(ci.DeviceID)
	}
	sub, err := s.identity.Subject(ci.PrincipalID)
	if err != nil {
		s.log.Error("loading grants failed", "principal", ci.PrincipalID, "err", err)
		return nil, "", http.StatusServiceUnavailable, "identity-unavailable"
	}
	if !sub.Active {
		return nil, "", http.StatusForbidden, authz.ReasonInactive
	}
	identity.ApplyCeiling(sub, ci.Ceiling)
	return sub, ci.DeviceID, 0, ""
}

// deny writes an authorization failure and logs it (never with a secret).
func (s *Server) deny(w http.ResponseWriter, r *http.Request, status int, scope authz.Scope, reason, principal string) {
	s.log.Warn("request denied", "path", r.URL.Path, "method", r.Method, "scope", string(scope),
		"reason", reason, "principal", principal)
	msg := "forbidden"
	switch status {
	case http.StatusUnauthorized:
		msg = "authentication required"
	case http.StatusServiceUnavailable:
		msg = "authorization unavailable"
	}
	s.writeJSON(w, status, map[string]string{"error": msg, "reason": reason})
}

// canAccess reports whether the request's principal may use scope on the
// resource (kind, id), given its recorded owner.
func (s *Server) canAccess(r *http.Request, scope authz.Scope, kind, id string) bool {
	sub := subjectFrom(r.Context())
	if sub == nil {
		return unitTestNoAuth && s.authMW == nil
	}
	owner := ""
	if s.identity != nil {
		o, err := s.identity.Owner(kind, id)
		if err != nil {
			s.log.Error("reading resource owner failed", "kind", kind, "err", err)
			return false
		}
		owner = o
	}
	return authz.Decide(sub, scope, &authz.Resource{Kind: kind, ID: id, Owner: owner}, time.Now()).Allow
}

// requireAccess is canAccess that writes the 403 itself.
func (s *Server) requireAccess(w http.ResponseWriter, r *http.Request, scope authz.Scope, kind, id string) bool {
	if s.canAccess(r, scope, kind, id) {
		return true
	}
	s.deny(w, r, http.StatusForbidden, scope, authz.ReasonOutOfBoundary, principalID(r))
	return false
}

// claim records the caller as owner of (kind, id) when nobody owns it, then
// checks the caller may use scope on it: its own resource, or any resource
// with a "*" grant. Ownership is never taken from the request body.
func (s *Server) claim(w http.ResponseWriter, r *http.Request, scope authz.Scope, kind, id string) bool {
	sub := subjectFrom(r.Context())
	if sub == nil {
		if unitTestNoAuth && s.authMW == nil {
			return true
		}
		s.deny(w, r, http.StatusUnauthorized, scope, authz.ReasonUnauthenticated, "")
		return false
	}
	if s.identity == nil || sub.ID == identity.LoopbackID {
		s.deny(w, r, http.StatusForbidden, scope, "cannot-own", sub.ID)
		return false
	}
	// The server's own approval sessions (DevOps commands, sandboxed tool
	// requests, orchestrations) belong to nobody: they can never be claimed,
	// so only a principal with a "*" grant decides there (E3 round 3, R3-3).
	if kind == resSession && reservedSession(id) {
		s.deny(w, r, http.StatusForbidden, scope, "reserved-session", sub.ID)
		return false
	}
	if _, err := s.identity.Claim(kind, id, sub.ID); err != nil {
		s.log.Error("claiming resource failed", "kind", kind, "err", err)
		s.deny(w, r, http.StatusServiceUnavailable, scope, "identity-unavailable", sub.ID)
		return false
	}
	return s.requireAccess(w, r, scope, kind, id)
}

// requireAll checks scope over every resource of its kind: only a "*" grant
// passes. It guards views that mix many principals' data (the cross-session
// comms feed, research reports, which have no owner yet).
func (s *Server) requireAll(w http.ResponseWriter, r *http.Request, scope authz.Scope) bool {
	return s.requireAccess(w, r, scope, resFeed, "all")
}

// holds reports whether the request's principal holds scope at all (a
// route-level check for mixed views such as /api/attention).
func (s *Server) holds(r *http.Request, scope authz.Scope) bool {
	sub := subjectFrom(r.Context())
	if sub == nil {
		return unitTestNoAuth && s.authMW == nil
	}
	return authz.Decide(sub, scope, nil, time.Now()).Allow
}

// recordOwner records the caller as owner of a resource it just created (a
// Forge job). A failure is logged, not fatal: the resource then has no owner
// and only "*" grants can read it, which fails closed.
func (s *Server) recordOwner(r *http.Request, kind, id string) {
	sub := subjectFrom(r.Context())
	if sub == nil || s.identity == nil || id == "" {
		return
	}
	if _, err := s.identity.Claim(kind, id, sub.ID); err != nil {
		s.log.Error("recording resource owner failed", "kind", kind, "err", err)
	}
}

func principalID(r *http.Request) string {
	if sub := subjectFrom(r.Context()); sub != nil {
		return sub.ID
	}
	return ""
}

// newSessionID generates a server-side session id when the client sends none,
// so every API-started session has an owner and nobody shares the empty id.
func newSessionID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "s-" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	}
	return "s-" + hex.EncodeToString(b)
}

// Resource kinds.
const (
	resSession = "session"
	resJob     = "job"
	resReport  = "report"
	resRun     = "orchestration"
	// resFeed is the cross-session comms feed: no one owns it, so only a "*"
	// grant (or an explicit feed:all grant) reads it.
	resFeed = "feed"
)

// reservedSession reports a session id the server uses for its own
// approvals (E3 round 3, R3-3): "devops" (brokerApprovalFunc in cmd), and
// the "sandbox:", "orchestration:" and "system:" families. Nobody may claim
// one.
func reservedSession(id string) bool {
	// Compared without case: some stores fold it (NTFS file names, the JSON
	// memory fallback before R9-10), so "SLACK-T1-U1" and "DEVOPS" are the
	// reserved ids too (ninth E3 review, R9-10).
	id = strings.ToLower(id)
	switch id {
	case "devops", "sandbox", "orchestration", "system":
		return true
	}
	// "slack-" is the Slack bridge's session for one person (slack-<team>-
	// <user>; messaging/slack.go). Unlike the other channels' "telegram:",
	// "whatsapp:" and "discord:", it has no colon, so validSessionID
	// accepts it: it must be reserved here, or the first API user to name
	// it would own that person's history and approvals (eighth E3 review,
	// R8-1).
	for _, p := range []string{"devops:", "sandbox:", "orchestration:", "system:", "slack-"} {
		if strings.HasPrefix(id, p) {
			return true
		}
	}
	return false
}
