package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/security"
)

// ErrAgentBusy signals the agent runtime's concurrency cap is reached; the
// submit handler maps it to 503. The runtime adapter (in start.go) translates
// the agents-package error into this one to keep api decoupled from agents.
var ErrAgentBusy = errors.New("api: agent runtime busy")

// AgentRuntime is the subset of the agent runtime the API needs. It is
// satisfied by *agents.Runtime; declaring it here keeps the api package
// decoupled from the agents package.
type AgentRuntime interface {
	Submit(ctx context.Context, userMsg, sessionID string) (<-chan string, error)
	Stats() AgentRuntimeStats
	// Approve resolves a pending tool-action approval for a session (the TUI
	// [Y]/[N]). On approval it executes the stashed action and returns a result
	// transcript; matched is false when no action was pending.
	Approve(sessionID string, approved bool) (transcript string, matched bool)
	// ListSessions returns stored conversation sessions (newest first).
	ListSessions() []SessionSummary
	// SessionHistory returns the persisted messages for a session.
	SessionHistory(sessionID string) []SessionMessage
}

// SessionSummary describes a stored conversation for /api/agents/history.
type SessionSummary struct {
	SessionID string    `json:"session_id"`
	Summary   string    `json:"summary"`
	UpdatedAt time.Time `json:"updated_at"`
}

// SessionMessage is one persisted conversation turn.
type SessionMessage struct {
	Role      string    `json:"role"`
	Content   string    `json:"content"`
	Timestamp time.Time `json:"timestamp"`
}

// AgentRuntimeStats mirrors the runtime's stats for the API. The wiring in
// start.go adapts agents.RuntimeStats into this type.
type AgentRuntimeStats struct {
	ActiveAgents  int   `json:"active_agents"`
	TotalMessages int64 `json:"total_messages"`
	QueueDepth    int   `json:"queue_depth"`
	// Memory-tier counts (the TUI code view's MEMORY panel).
	Skills   int `json:"skills"`
	Episodes int `json:"episodes"`
	Sessions int `json:"sessions"`
}

// SetAgentRuntime wires the agent runtime backing the /api/agents endpoints.
// When nil, those endpoints return 503.
func (s *Server) SetAgentRuntime(rt AgentRuntime) { s.agentRuntime = rt }

// agentRateLimiter exposes the submit rate limiter so tests can freeze its
// clock for deterministic assertions.
func (s *Server) agentRateLimiter() *security.HTTPRateLimiter { return s.agentLimiter }

// agentSubmitRequest is the POST /api/agents/submit body.
type agentSubmitRequest struct {
	Message   string `json:"message"`
	SessionID string `json:"session_id"`
	// Check is an /agent run's completion check (Phase 3): a command that
	// must pass before the run counts as completed. Same as writing
	// --check "<command>" in the message.
	Check string `json:"check,omitempty"`
	// Workspace names the folder an /agent run works in (GET /api/workspaces);
	// empty means the server's default.
	Workspace string `json:"workspace,omitempty"`
	// Network asks for the run's network, "on" or "off" (Phase 4). It is a
	// request: turning the network on beyond the server's default waits for
	// an approval, and the run says what it got.
	Network string `json:"network,omitempty"`
	// Mode is the chat's mode (R3): "ask" (answers only), "assist" (reads
	// only) or "operate" (changes things, behind approvals). The server
	// remembers it per chat; message text can't change it.
	Mode string `json:"mode,omitempty"`
	// AutonomyLevel is the canonical form (owner decision Q-4): "L1"
	// (Assisted, the mode assist) or "L2" (Approval, the mode operate).
	// L0, L3 and L4 are refused until the server enforces them. With both
	// fields set they must agree.
	AutonomyLevel string `json:"autonomy_level,omitempty"`
	// GrantID names an L3/L4 authorization envelope; the message must be
	// exactly its task, in its chat, from the person who created it.
	GrantID string `json:"grant_id,omitempty"`
}

// maxCheckLen bounds a declared completion check.
const maxCheckLen = 500

// applyCheck adds a declared completion check to an /agent or /team message. The
// check goes through the same parsing (and, when it runs, the same approval)
// as one typed with --check.
func applyCheck(message, check string) (string, error) {
	check = strings.TrimSpace(check)
	if check == "" {
		return message, nil
	}
	trimmed := strings.TrimLeft(message, " ")
	cmd := "/agent "
	rest, ok := strings.CutPrefix(trimmed, cmd)
	if !ok {
		cmd = "/team "
		rest, ok = strings.CutPrefix(trimmed, cmd)
	}
	if !ok {
		return "", errors.New("check applies only to /agent and /team messages")
	}
	if len(check) > maxCheckLen || strings.ContainsAny(check, "\"\r\n") {
		return "", fmt.Errorf("check must be one line of at most %d characters without double quotes", maxCheckLen)
	}
	if strings.Contains(" "+rest, " --check") {
		return "", errors.New("the message already has --check; send one or the other")
	}
	return cmd + `--check "` + check + `" ` + rest, nil
}

// agentSubmitResponse is the JSON (non-SSE) reply.
type agentSubmitResponse struct {
	Response  string `json:"response"`
	SessionID string `json:"session_id"`
	// Truncated: the reply hit the size cap and was cut (see cutReply).
	Truncated bool `json:"truncated,omitempty"`
}

// cutReply ends a reply cut at the size cap on a whole line, and never
// inside an approval card: from the last approval line on, the reply is
// replaced by a pointer to where the card is shown whole (doc 38 §13.25
// R18-5).
func cutReply(s string) string {
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	} else {
		s = ""
	}
	if i := strings.LastIndex(s, "[APPROVAL_REQUIRED"); i >= 0 && (i == 0 || s[i-1] == '\n') {
		s = s[:i] + "🔐 An approval card was here, but the reply was too long to return whole. " +
			"Open it on the dashboard or the Gubern app to read it and decide."
	}
	return s + "\n…(reply cut at the size limit)"
}

// sessionIDPattern allows only characters that are safe as a single path
// element: letters, digits, '-', '_', and '.', 1–64 chars. It deliberately
// excludes '/' and '\\' (path separators) and rejects "." / ".." traversal.
var sessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// validSessionID reports whether id is a safe session identifier (no path
// traversal). "." and ".." are rejected even though they match the charset.
func validSessionID(id string) bool {
	if id == "." || id == ".." {
		return false
	}
	return sessionIDPattern.MatchString(id)
}

// maxAgentResponseBytes caps the buffered non-SSE agent response so a runaway
// generation cannot exhaust server memory (production audit L1).
const maxAgentResponseBytes = 8 << 20 // 8MB

// handleAgentSubmit submits a user message to the coordinator and returns its
// response. If the client sends Accept: text/event-stream, response chunks are
// streamed as Server-Sent Events; otherwise a single JSON object is returned.
func (s *Server) handleAgentSubmit(w http.ResponseWriter, r *http.Request) {
	if s.agentRuntime == nil {
		http.Error(w, "agent runtime not configured", http.StatusServiceUnavailable)
		return
	}
	// AI generations and their SSE streams routinely outlive the server's
	// 60s WriteTimeout; this request is bounded by the runtime instead.
	allowLongResponse(w)
	var req agentSubmitRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if req.Message == "" {
		http.Error(w, "message is required", http.StatusBadRequest)
		return
	}
	msg, err := applyCheck(req.Message, req.Check)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	req.Message = msg
	if req.Workspace != "" {
		if s.workspaces == nil {
			http.Error(w, "workspaces not available", http.StatusBadRequest)
			return
		}
		dir, err := s.workspaces.Resolve(req.Workspace)
		if err != nil {
			http.Error(w, "unknown workspace", http.StatusBadRequest)
			return
		}
		// The folder rides in the request context, which the run keeps.
		r = r.WithContext(agentevents.WithWorkspace(r.Context(), dir))
	}
	switch req.Network {
	case "":
	case "on", "off":
		r = r.WithContext(agentevents.WithNetworkRequest(r.Context(), req.Network))
	default:
		http.Error(w, `network must be "on" or "off"`, http.StatusBadRequest)
		return
	}
	// A client-supplied session_id flows into a filesystem path in the memory
	// store; reject anything that is not a plain id so it cannot traverse out
	// of the session directory (production audit H1). An empty id is allowed —
	// the runtime generates one server-side.
	if req.SessionID != "" && !validSessionID(req.SessionID) {
		http.Error(w, "invalid session_id (allowed: letters, digits, '-', '_', '.', max 64)", http.StatusBadRequest)
		return
	}
	// The session belongs to whoever starts it; continuing someone else's
	// session needs a "*" grant (milestone A, resource ownership).
	if req.SessionID == "" {
		req.SessionID = newSessionID()
	}
	if !s.claim(w, r, authz.AgentsRun, resSession, req.SessionID) {
		return
	}
	// The autonomy level (Q-4), decided by the server: requested values are
	// checked and remembered; L3/L4 only under a matching grant.
	auto, aerr := s.resolveAutonomy(r, req.SessionID, req.AutonomyLevel, req.Mode, req.GrantID, req.Message)
	if aerr != nil {
		var es errStatus
		if errors.As(aerr, &es) {
			http.Error(w, es.msg, es.code)
			return
		}
		http.Error(w, aerr.Error(), http.StatusBadRequest)
		return
	}
	if auto.Grant != nil {
		// An authorized run goes to the agent loop with its envelope.
		req.Message = "/agent " + strings.TrimSpace(req.Message)
	}
	r = r.WithContext(s.withAutonomy(r.Context(), auto))
	w.Header().Set("X-Gubern-Mode", auto.Intent)
	w.Header().Set("X-Gubern-Autonomy-Level", auto.Level)

	// ?events=1 with Accept: text/event-stream asks for the structured event
	// stream (dashboard, mobile app): text, tool steps and approvals on one
	// ordered channel. Without it the classic chunk stream is unchanged.
	// With the event log, the structured stream is a recorded, resumable run.
	if s.events != nil && wantsSSE(r) && r.URL.Query().Get("events") == "1" {
		s.submitLoggedRun(w, r, req.Message, req.SessionID)
		return
	}
	ctx := r.Context()
	var evCh chan agentevents.Event
	if wantsSSE(r) && r.URL.Query().Get("events") == "1" {
		evCh = make(chan agentevents.Event, 256)
		done := r.Context().Done()
		ctx = agentevents.WithSink(ctx, func(ev agentevents.Event) {
			select {
			case evCh <- ev:
			case <-done:
			}
		})
	}

	ch, err := s.agentRuntime.Submit(ctx, req.Message, req.SessionID)
	if err != nil {
		// Concurrency cap reached → 503 (retryable); other errors → 500.
		if errors.Is(err, ErrAgentBusy) {
			http.Error(w, "agent runtime busy", http.StatusServiceUnavailable)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	if evCh != nil {
		s.streamAgentEvents(w, r, ch, evCh)
		return
	}
	if wantsSSE(r) {
		s.streamAgentSSE(w, r, ch)
		return
	}

	// Non-streaming: collect the response with a Builder (no O(n²) concat) and
	// a hard size cap so a runaway generation can't exhaust memory (L1).
	var b strings.Builder
	truncated := false
	for chunk := range ch {
		if b.Len()+len(chunk) > maxAgentResponseBytes {
			b.WriteString(chunk[:maxAgentResponseBytes-b.Len()])
			truncated = true
			// Drain the rest so the producer goroutine isn't blocked.
			//nolint:revive // intentional drain of remaining chunks
			for range ch {
			}
			break
		}
		b.WriteString(chunk)
	}
	out := b.String()
	if truncated {
		s.log.Warn("agent response truncated at cap", "cap_bytes", maxAgentResponseBytes, "session", req.SessionID)
		out = cutReply(out)
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(agentSubmitResponse{Response: out, SessionID: req.SessionID, Truncated: truncated}); err != nil {
		s.log.Error("encoding agent submit response", "err", err)
	}
}

// streamAgentSSE writes response chunks as Server-Sent Events until the channel
// closes, then sends a terminal "done" event.
func (s *Server) streamAgentSSE(w http.ResponseWriter, r *http.Request, ch <-chan string) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	for {
		select {
		case <-r.Context().Done():
			return
		case chunk, open := <-ch:
			if !open {
				fmt.Fprint(w, "event: done\ndata: {}\n\n")
				flusher.Flush()
				return
			}
			data, _ := json.Marshal(map[string]string{"chunk": chunk})
			fmt.Fprintf(w, "data: %s\n\n", data)
			flusher.Flush()
		}
	}
}

// streamAgentEvents writes the structured event stream: one SSE event per
// agentevents.Event ("event: <type>"), then "event: done". The runtime's text
// channel is drained only to learn when the run ends: in events mode text is
// delivered as "text" events, in order with the tool and approval events.
func (s *Server) streamAgentEvents(w http.ResponseWriter, r *http.Request, ch <-chan string, evCh <-chan agentevents.Event) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	write := func(ev agentevents.Event) {
		data, err := json.Marshal(ev)
		if err != nil {
			return
		}
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, data)
		flusher.Flush()
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case ev := <-evCh:
			write(ev)
		case _, open := <-ch:
			if open {
				continue
			}
			// Every event was handed to the sink before the runtime closed
			// the channel, so whatever is buffered is the complete tail.
			for {
				select {
				case ev := <-evCh:
					write(ev)
					continue
				default:
				}
				break
			}
			fmt.Fprint(w, "event: done\ndata: {}\n\n")
			flusher.Flush()
			return
		}
	}
}

// pendingLister is implemented by runtimes that can list pending approvals.
type pendingLister interface {
	PendingApprovals() []agentevents.Pending
}

// handleAgentPending lists actions waiting for a human decision across
// sessions (GET /api/agents/pending), for the dashboard Inbox and the app.
func (s *Server) handleAgentPending(w http.ResponseWriter, r *http.Request) {
	pending := []agentevents.Pending{}
	if lister, ok := s.agentRuntime.(pendingLister); ok && s.agentRuntime != nil {
		for _, p := range lister.PendingApprovals() {
			if s.canAccess(r, authz.ApprovalsRead, resSession, p.SessionID) {
				pending = append(pending, p)
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"pending": pending})
}

// agentApproveRequest is the POST /api/agents/approve body.
type agentApproveRequest struct {
	SessionID string `json:"session_id"`
	Approved  bool   `json:"approved"`
	// ActionID, when set, binds the decision to the action with that id
	// (shown as "(action <id>)" on the approval line). A mismatch is a 409
	// and leaves the pending action alone.
	ActionID string `json:"action_id,omitempty"`
}

// actionBoundApprover is implemented by runtimes that can bind an approval
// to a specific pending action.
type actionBoundApprover interface {
	ApproveAction(sessionID, actionID string, approved bool) (transcript string, matched bool, err error)
}

// handleAgentApprove resolves a pending tool-action approval for a session.
func (s *Server) handleAgentApprove(w http.ResponseWriter, r *http.Request) {
	if s.agentRuntime == nil {
		http.Error(w, "agent runtime not configured", http.StatusServiceUnavailable)
		return
	}
	// Approval executes the pending tool server-side, which can be slow.
	allowLongResponse(w)
	var req agentApproveRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if req.SessionID == "" {
		http.Error(w, "session_id is required", http.StatusBadRequest)
		return
	}
	if !s.requireAccess(w, r, authz.ApprovalsDecide, resSession, req.SessionID) {
		return
	}
	// A paired device approves only through the step-up endpoint (H).
	if deviceFrom(r.Context()) != "" && req.Approved {
		s.deny(w, r, http.StatusForbidden, authz.ApprovalsDecide, "stepup-required", principalID(r))
		return
	}
	// With the approval service every decision names its decider and goes
	// through the one decision path (milestone B).
	if dec, ok := s.agentRuntime.(approvalDecider); ok && s.approvalStore != nil {
		tr, a, err := dec.DecideApproval(r.Context(), req.SessionID, req.ActionID, req.Approved, "",
			approvals.Decider{PrincipalID: principalID(r), Channel: "api"})
		if err != nil {
			s.writeApprovalError(w, err, a)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"resolved": true, "result": tr, "approval_id": a.ID, "decided_by": a.DecidedBy})
		return
	}
	var transcript string
	var matched bool
	if req.ActionID != "" {
		bound, ok := s.agentRuntime.(actionBoundApprover)
		if !ok {
			http.Error(w, "action_id is not supported by this runtime", http.StatusNotImplemented)
			return
		}
		var err error
		transcript, matched, err = bound.ApproveAction(req.SessionID, req.ActionID, req.Approved)
		if err != nil {
			http.Error(w, "action_id does not match the pending action", http.StatusConflict)
			return
		}
	} else {
		transcript, matched = s.agentRuntime.Approve(req.SessionID, req.Approved)
	}
	if !matched {
		http.Error(w, "no pending approval for session", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"resolved": true, "result": transcript})
}

// handleAgentHistory lists stored conversation sessions.
func (s *Server) handleAgentHistory(w http.ResponseWriter, r *http.Request) {
	if s.agentRuntime == nil {
		http.Error(w, "agent runtime not configured", http.StatusServiceUnavailable)
		return
	}
	sessions := []SessionSummary{}
	for _, ss := range s.agentRuntime.ListSessions() {
		if s.canAccess(r, authz.SessionsRead, resSession, ss.SessionID) {
			sessions = append(sessions, ss)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"sessions": sessions})
}

// handleAgentSessionHistory returns the messages for one session.
func (s *Server) handleAgentSessionHistory(w http.ResponseWriter, r *http.Request) {
	if s.agentRuntime == nil {
		http.Error(w, "agent runtime not configured", http.StatusServiceUnavailable)
		return
	}
	id := r.PathValue("id")
	if id == "" {
		http.Error(w, "session id required", http.StatusBadRequest)
		return
	}
	if !validSessionID(id) {
		http.Error(w, "invalid session id", http.StatusBadRequest)
		return
	}
	if !s.requireAccess(w, r, authz.SessionsRead, resSession, id) {
		return
	}
	msgs := s.agentRuntime.SessionHistory(id)
	if msgs == nil {
		msgs = []SessionMessage{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"session_id": id, "messages": msgs})
}

// handleAgentStatus returns the runtime stats.
func (s *Server) handleAgentStatus(w http.ResponseWriter, _ *http.Request) {
	if s.agentRuntime == nil {
		http.Error(w, "agent runtime not configured", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(s.agentRuntime.Stats()); err != nil {
		s.log.Error("encoding agent status", "err", err)
	}
}

// wantsSSE reports whether the client requested Server-Sent Events. It parses
// the comma-separated Accept header (with optional ;q= params) rather than
// matching exactly, so real clients sending "text/event-stream, */*" are
// recognised.
func wantsSSE(r *http.Request) bool {
	accept := r.Header.Get("Accept")
	for _, part := range strings.Split(accept, ",") {
		mediaType := strings.TrimSpace(strings.Split(part, ";")[0])
		if strings.EqualFold(mediaType, "text/event-stream") {
			return true
		}
	}
	return false
}

// rateLimitAgents applies the per-IP agent submit rate limiter, returning 429
// with a Retry-After header when exceeded.
func (s *Server) rateLimitAgents(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.agentLimiter != nil && !s.agentLimiter.Allow(clientIP(r)) {
			w.Header().Set("Retry-After", "6")
			http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
			return
		}
		h.ServeHTTP(w, r)
	})
}
