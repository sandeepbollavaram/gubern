package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/agents"
	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/autonomy"
)

// Autonomy levels L0–L4 over the API (owner decision Q-4). The server
// resolves every request's level itself, from what is stored for the chat,
// the person and the server; a client asks for a change, the server checks
// and records it. L3 and L4 exist only as grants a person creates, which a
// run must name and match exactly.

// SetAutonomyStore wires the durable autonomy store.
func (s *Server) SetAutonomyStore(st *autonomy.Store) {
	s.autonomy = st
	if st != nil {
		// Every grant check also asks whether the grant's person may still
		// run agents (E3 round 4, R4-3): it reads s.identity when called, so
		// the order of the Set calls doesn't matter.
		st.SetHolderCheck(s.principalCanRun)
	}
}

// levelNames are the levels as clients show them.
var levelNames = map[string]string{
	agentevents.LevelL0: "Manual", agentevents.LevelL1: "Assisted", agentevents.LevelL2: "Approval",
	agentevents.LevelL3: "Autonomous", agentevents.LevelL4: "Continuous",
}

// modeForLevel is the interaction intent a level implies when the client
// names none: L0 none (the level restricts), L1 assist, L2 and up operate.
func modeForLevel(level string) string {
	switch level {
	case agentevents.LevelL0:
		return ""
	case agentevents.LevelL1:
		return agentevents.ModeAssist
	}
	return agentevents.ModeOperate
}

// resolvedAutonomy is what a request runs with.
type resolvedAutonomy struct {
	Level, Intent, Source string
	Grant                 *autonomy.Record
}

// errStatus carries an HTTP status with a refusal.
type errStatus struct {
	code int
	msg  string
}

func (e errStatus) Error() string { return e.msg }

// resolveAutonomy decides a request's level and intent. Requested values
// (autonomy_level, or the legacy mode alias) are checked and remembered for
// the chat; otherwise the chat's stored setting, then the person's default,
// then the server's default apply. A grant_id makes it an L3/L4 run of
// exactly that grant's task.
func (s *Server) resolveAutonomy(r *http.Request, session, level, mode, grantID, message string) (resolvedAutonomy, error) {
	who := principalID(r)
	if grantID != "" {
		if s.autonomy == nil {
			return resolvedAutonomy{}, errStatus{http.StatusServiceUnavailable, "autonomy grants are not available on this server"}
		}
		if level != "" && level != agentevents.LevelL3 && level != agentevents.LevelL4 {
			return resolvedAutonomy{}, errStatus{http.StatusBadRequest, "a grant_id runs at L3 or L4"}
		}
		g, err := s.autonomy.UseGrant(grantID, who, session, message)
		if err != nil {
			s.audit(who, "autonomy.grant.refused", "grant:"+grantID, map[string]any{"session": session, "reason": err.Error()})
			code := http.StatusForbidden
			if errors.Is(err, autonomy.ErrNotFound) {
				code = http.StatusNotFound
			}
			return resolvedAutonomy{}, errStatus{code, err.Error()}
		}
		// An L4 grant runs only on its own trigger (its schedule or its
		// webhook), where slots are claimed and the rate is bounded. Sent
		// with a request it would run on demand, any number of times, from
		// anywhere (E3 round 4, R4-1).
		if g.Level == agentevents.LevelL4 {
			s.audit(who, "autonomy.grant.refused", "grant:"+g.ID, map[string]any{"session": session, "reason": "an L4 grant runs only on its schedule or webhook"})
			return resolvedAutonomy{}, errStatus{http.StatusForbidden, "an L4 grant runs only on its schedule or its webhook, not on request"}
		}
		s.audit(who, "autonomy.grant.used", "grant:"+g.ID, map[string]any{"session": session, "level": g.Level, "uses": g.Uses})
		return resolvedAutonomy{Level: g.Level, Intent: agentevents.ModeOperate, Source: "grant", Grant: &g}, nil
	}
	switch level {
	case "":
	case agentevents.LevelL3, agentevents.LevelL4:
		return resolvedAutonomy{}, errStatus{http.StatusBadRequest, "L3 and L4 run only under a grant: create one, then send its grant_id"}
	default:
		level = strings.ToUpper(strings.TrimSpace(level))
		if !autonomy.ValidLevel(level) {
			return resolvedAutonomy{}, errStatus{http.StatusBadRequest, `autonomy_level must be "L0", "L1" or "L2" (L3 and L4 need a grant)`}
		}
	}
	if mode != "" && !agentevents.ValidMode(mode) {
		return resolvedAutonomy{}, errStatus{http.StatusBadRequest, `mode must be "ask", "assist" or "operate"`}
	}
	if level != "" && mode != "" {
		// The alias may only narrow: Ask fits any level; otherwise it must
		// say the same thing.
		if mode != agentevents.ModeAsk && agentevents.LevelForMode(mode) != level {
			return resolvedAutonomy{}, errStatus{http.StatusBadRequest, "mode and autonomy_level disagree"}
		}
	}
	if level == "" && mode != "" {
		level = agentevents.LevelForMode(mode) // legacy alias: ask, assist L1; operate L2 (never higher)
	}
	if level != "" {
		intent := mode
		if intent == "" {
			intent = modeForLevel(level)
		}
		if err := s.setChatLevel(r, session, level, intent); err != nil {
			return resolvedAutonomy{}, err
		}
		return s.capToPerson(who, resolvedAutonomy{Level: level, Intent: intent, Source: "chat"}), nil
	}
	return s.capToPerson(who, s.storedAutonomy(who, session)), nil
}

// capToPerson makes the person's own level a ceiling: the effective level is
// never higher than what they set for themselves, whatever a chat or a
// request says (effective = min of the settings, D17; E3 review F6).
// Grants (L3/L4, created by the person) are not capped here.
func (s *Server) capToPerson(who string, a resolvedAutonomy) resolvedAutonomy {
	if s.autonomy == nil || who == "" {
		return a
	}
	st, ok, err := s.autonomy.Get(autonomy.KindUser, who)
	if err != nil || !ok || autonomy.Rank(a.Level) <= autonomy.Rank(st.Level) {
		return a
	}
	intent := a.Intent
	if intent != agentevents.ModeAsk {
		intent = modeForLevel(st.Level)
	}
	return resolvedAutonomy{Level: st.Level, Intent: intent, Source: "person"}
}

// storedAutonomy is the chat's level without a request to change it.
func (s *Server) storedAutonomy(who, session string) resolvedAutonomy {
	if s.autonomy != nil {
		if st, ok, err := s.autonomy.Get(autonomy.KindSession, session); err == nil && ok {
			return resolvedAutonomy{Level: st.Level, Intent: st.Intent, Source: "chat"}
		}
	}
	// Chats from before levels were stored keep their in-memory mode.
	s.modes.mu.Lock()
	m, had := s.modes.byID[session]
	s.modes.mu.Unlock()
	if had {
		return resolvedAutonomy{Level: agentevents.LevelForMode(m), Intent: m, Source: "chat"}
	}
	if s.autonomy != nil && who != "" {
		if st, ok, err := s.autonomy.Get(autonomy.KindUser, who); err == nil && ok {
			return resolvedAutonomy{Level: st.Level, Intent: modeForLevel(st.Level), Source: "person"}
		}
	}
	def, _ := s.chatMode(session, "") // the server default (D17: assist)
	s.modes.mu.Lock()
	delete(s.modes.byID, session) // chatMode remembers nothing for a read
	s.modes.mu.Unlock()
	return resolvedAutonomy{Level: agentevents.LevelForMode(def), Intent: def, Source: "server"}
}

// setChatLevel stores a chat's level and intent, auditing every change.
func (s *Server) setChatLevel(r *http.Request, session, level, intent string) error {
	who := principalID(r)
	prev := s.storedAutonomy(who, session)
	// A raise widens authority: its audit record is written first, or the
	// level isn't changed, whichever route asked (a submit too; D19; E3
	// round 2, R2-4). Lowering never waits on the audit.
	if autonomy.Rank(level) > autonomy.Rank(prev.Level) && s.auditLog != nil {
		if err := s.auditLog.Append(r.Context(), who, "autonomy.level_raise.intent", "session:"+session,
			map[string]any{"from": prev.Level, "to": level, "device": deviceFrom(r.Context())}); err != nil {
			s.log.Error("level raise refused: its audit record could not be written", "session", session, "err", err)
			return errStatus{http.StatusServiceUnavailable, "audit-unavailable: the audit log can't be written, so the level can't be raised"}
		}
	}
	if s.autonomy != nil {
		if _, _, err := s.autonomy.Set(autonomy.KindSession, session, level, intent, who); err != nil {
			return errStatus{http.StatusBadRequest, err.Error()}
		}
	}
	s.modes.mu.Lock()
	if s.modes.byID == nil {
		s.modes.byID = map[string]string{}
	}
	if intent != "" {
		s.modes.byID[session] = intent
	} else {
		delete(s.modes.byID, session)
	}
	s.modes.mu.Unlock()
	if prev.Level != level || prev.Intent != intent {
		s.audit(who, "autonomy.level_changed", "session:"+session, map[string]any{
			"from": prev.Level, "to": level, "intent_from": prev.Intent, "intent": intent,
			"raised": autonomy.Rank(level) > autonomy.Rank(prev.Level), "device": deviceFrom(r.Context()),
		})
	}
	return nil
}

// withAutonomy puts the resolved level (and grant) into the request context.
func (s *Server) withAutonomy(ctx context.Context, a resolvedAutonomy) context.Context {
	ctx = agentevents.WithLevel(ctx, a.Level)
	if a.Intent != "" {
		ctx = agentevents.WithMode(ctx, a.Intent)
	}
	if a.Grant != nil {
		g := a.Grant.Grant
		ctx = agentevents.WithGrant(ctx, &g, s.autonomy)
		if g.Workspace != "" {
			ctx = agentevents.WithWorkspace(ctx, g.Workspace)
		}
	}
	return ctx
}

// autonomyView is GET /api/autonomy: the effective level and what it means,
// computed by the server.
type autonomyView struct {
	SessionID    string               `json:"session_id"`
	Level        string               `json:"level"`
	LevelName    string               `json:"level_name"`
	Intent       string               `json:"intent"`
	Source       string               `json:"source"`
	Capabilities agents.Capabilities  `json:"capabilities"`
	Preview      *agents.Capabilities `json:"preview,omitempty"`
	Grant        *autonomy.Record     `json:"grant,omitempty"`
	GrantState   string               `json:"grant_state,omitempty"`
	Schedule     []autonomy.SlotRun   `json:"schedule_history,omitempty"`
	Levels       []levelInfo          `json:"levels"`
	Stopped      bool                 `json:"emergency_stopped"`
	Pending      int                  `json:"pending_approvals"`
	Limits       map[string]any       `json:"limits"`
	Stored       bool                 `json:"durable"`
}

type levelInfo struct {
	Level     string `json:"level"`
	Name      string `json:"name"`
	NeedGrant bool   `json:"needs_grant"`
}

// handleAutonomyGet serves GET /api/autonomy?session_id=&grant_id=.
func (s *Server) handleAutonomyGet(w http.ResponseWriter, r *http.Request) {
	session := strings.TrimSpace(r.URL.Query().Get("session_id"))
	if session != "" && !validSessionID(session) {
		http.Error(w, "invalid session_id", http.StatusBadRequest)
		return
	}
	// A chat's level and pending approvals are the chat's owner's to read
	// (E3 review F9). A chat nobody owns yet (a new chat) shows the default.
	if session != "" && s.identity != nil {
		if owner, err := s.identity.Owner(resSession, session); err != nil || (owner != "" && !s.canAccess(r, authz.SessionsRead, resSession, session)) {
			http.Error(w, "session not found", http.StatusNotFound)
			return
		}
	}
	who := principalID(r)
	a := s.storedAutonomy(who, session)
	var g *autonomy.Record
	if id := r.URL.Query().Get("grant_id"); id != "" && s.autonomy != nil {
		rec, err := s.autonomy.GetGrant(id)
		if err != nil || (rec.PrincipalID != who && !s.canAccess(r, authz.SystemManage, "system", "")) {
			http.Error(w, "grant not found", http.StatusNotFound)
			return
		}
		g = &rec
		a = resolvedAutonomy{Level: rec.Level, Intent: agentevents.ModeOperate, Source: "grant", Grant: &rec}
	}
	v := autonomyView{SessionID: session, Level: a.Level, LevelName: levelNames[a.Level], Intent: a.Intent, Source: a.Source, Stored: s.autonomy != nil}
	var eg *agentevents.Grant
	if g != nil {
		eg = &g.Grant
		v.Grant, v.GrantState = g, g.State(time.Now())
		if g.Level == agentevents.LevelL4 {
			v.Schedule, _ = s.autonomy.History(g.ID, 20)
		}
	}
	v.Capabilities = agents.DescribeLevel(a.Level, a.Intent, eg)
	// What a change would mean, computed here, so a client can show it
	// before asking to raise the level (nothing changes).
	if pl := strings.ToUpper(r.URL.Query().Get("preview_level")); pl != "" {
		if !autonomy.ValidLevel(pl) || autonomy.Rank(pl) > 2 {
			http.Error(w, "preview_level must be L0, L1 or L2", http.StatusBadRequest)
			return
		}
		pv := agents.DescribeLevel(pl, modeForLevel(pl), nil)
		v.Preview = &pv
	}
	for _, l := range []string{agentevents.LevelL0, agentevents.LevelL1, agentevents.LevelL2, agentevents.LevelL3, agentevents.LevelL4} {
		v.Levels = append(v.Levels, levelInfo{Level: l, Name: levelNames[l], NeedGrant: autonomy.Rank(l) >= 3})
	}
	if st, ok := s.agentRuntime.(EmergencyStopper); ok && s.agentRuntime != nil {
		v.Stopped = st.EmergencyState().Stopped
	}
	if s.approvalStore != nil && session != "" {
		if list, err := s.approvalStore.List(approvals.Filter{Status: approvals.Pending, SessionID: session}); err == nil {
			v.Pending = len(list)
		}
	}
	v.Limits = map[string]any{
		"default_run_tokens": 250000, "default_run_minutes": int((agents.AgentRunTimeout).Minutes()),
		"default_child_depth": 3, "child_tree_tokens": agents.MaxChildTreeTokens,
		"l3_max_hours": int(autonomy.MaxL3Window.Hours()), "l4_max_days": int(autonomy.MaxL4Window.Hours() / 24), "l4_min_interval_minutes": autonomy.MinInterval,
	}
	if g != nil {
		v.Limits["run_tokens"], v.Limits["max_steps"], v.Limits["max_depth"], v.Limits["max_fanout"] = g.TokenBudget, g.MaxSteps, g.MaxDepth, g.MaxFanout
		v.Limits["expires_at"] = g.ExpiresAt
	}
	s.writeJSON(w, http.StatusOK, v)
}

// handleAutonomySet serves PUT /api/autonomy {"session_id"|"scope", "level",
// "intent", "confirm"}: a chat's level, or the person's default for new
// chats (scope "person"). Raising needs confirm: true, sent after the client
// showed what the new level allows.
func (s *Server) handleAutonomySet(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SessionID string `json:"session_id"`
		Scope     string `json:"scope"` // "chat" (default) or "person"
		Level     string `json:"level"`
		Intent    string `json:"intent"`
		Confirm   bool   `json:"confirm"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	level := strings.ToUpper(strings.TrimSpace(req.Level))
	if !autonomy.ValidLevel(level) || autonomy.Rank(level) > 2 {
		http.Error(w, `level must be "L0", "L1" or "L2" (L3 and L4 need a grant: POST /api/autonomy/grants)`, http.StatusBadRequest)
		return
	}
	if req.Intent != "" && !agentevents.ValidMode(req.Intent) {
		http.Error(w, `intent must be "ask", "assist" or "operate"`, http.StatusBadRequest)
		return
	}
	if req.Intent != "" && req.Intent != agentevents.ModeAsk && agentevents.LevelForMode(req.Intent) != level && level != agentevents.LevelL0 {
		http.Error(w, "intent and level disagree", http.StatusBadRequest)
		return
	}
	who := principalID(r)
	intent := req.Intent
	if intent == "" {
		intent = modeForLevel(level)
	}
	if req.Scope == "person" {
		if s.autonomy == nil {
			http.Error(w, "durable autonomy settings are not available on this server", http.StatusServiceUnavailable)
			return
		}
		prev, _, _ := s.autonomy.Get(autonomy.KindUser, who)
		if autonomy.Rank(level) > autonomy.Rank(prev.Level) && prev.Level != "" && !req.Confirm {
			s.writeJSON(w, http.StatusConflict, map[string]string{"error": "raising the level needs confirm: true", "reason": "confirm-raise"})
			return
		}
		// A raise widens authority: its audit record first, or no change
		// (D19; E3 review F7). Lowering never waits on the audit.
		if autonomy.Rank(level) > autonomy.Rank(prev.Level) &&
			!s.requireAudit(w, r, "autonomy.level_raise.intent", "person:"+who, map[string]any{"from": prev.Level, "to": level}) {
			return
		}
		if _, _, err := s.autonomy.Set(autonomy.KindUser, who, level, "", who); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		s.audit(who, "autonomy.level_changed", "person:"+who, map[string]any{"from": prev.Level, "to": level, "device": deviceFrom(r.Context())})
		s.writeJSON(w, http.StatusOK, map[string]any{"scope": "person", "level": level})
		return
	}
	if req.SessionID == "" || !validSessionID(req.SessionID) {
		http.Error(w, "session_id is required", http.StatusBadRequest)
		return
	}
	if !s.claim(w, r, authz.AgentsRun, resSession, req.SessionID) {
		return
	}
	prev := s.storedAutonomy(who, req.SessionID)
	if autonomy.Rank(level) > autonomy.Rank(prev.Level) && !req.Confirm {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "raising the level needs confirm: true", "reason": "confirm-raise"})
		return
	}
	// A raise's audit record is written first inside setChatLevel (D19).
	if err := s.setChatLevel(r, req.SessionID, level, intent); err != nil {
		var es errStatus
		if errors.As(err, &es) {
			http.Error(w, es.msg, es.code)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"session_id": req.SessionID, "level": level, "intent": intent})
}

// grantRequestBody is POST /api/autonomy/grants.
type grantRequestBody struct {
	Level       string   `json:"level"`
	SessionID   string   `json:"session_id"`
	Task        string   `json:"task"`
	Workspace   string   `json:"workspace"`
	Operations  []string `json:"operations"`
	Commands    []string `json:"commands"`
	Network     string   `json:"network"`
	TokenBudget int      `json:"token_budget"`
	MaxSteps    int      `json:"max_steps"`
	MaxDepth    int      `json:"max_depth"`
	MaxFanout   int      `json:"max_fanout"`
	Check       string   `json:"check"`
	Minutes     int      `json:"minutes"`          // L3 time limit
	Days        int      `json:"days"`             // L4 lifetime
	Interval    int      `json:"interval_minutes"` // L4 schedule
	MaxRetries  int      `json:"max_retries"`
	EventSource string   `json:"event_source"` // "webhook", "file" or "git" (E6)
	Watch       string   `json:"watch"`        // a file automation's path (relative to its workspace), or a git automation's branch
	Cron        string   `json:"cron"`         // L4 schedule as a cron expression (E6)
	Confirm     bool     `json:"confirm"`
	// DryRun validates and returns what the envelope would allow, without
	// creating it: the review step before activation.
	DryRun bool `json:"dry_run"`
}

func knownTool(name string) bool {
	for _, n := range agents.KnownToolNames() {
		if n == name {
			return true
		}
	}
	return false
}

// handleGrantCreate serves POST /api/autonomy/grants: a person, at the
// computer (not a paired device or a channel), authorizes an L3 run or an
// L4 schedule, after seeing its envelope (confirm: true).
func (s *Server) handleGrantCreate(w http.ResponseWriter, r *http.Request) {
	if s.autonomy == nil {
		http.Error(w, "autonomy grants are not available on this server", http.StatusServiceUnavailable)
		return
	}
	who := principalID(r)
	if sub := subjectFrom(r.Context()); sub == nil || sub.Kind != authz.Person {
		s.deny(w, r, http.StatusForbidden, authz.AgentsRun, "grant-needs-a-person", who)
		return
	}
	if deviceFrom(r.Context()) != "" {
		s.deny(w, r, http.StatusForbidden, authz.AgentsRun, "grant-at-the-pc-only", who)
		return
	}
	var b grantRequestBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&b); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if !b.Confirm && !b.DryRun {
		s.writeJSON(w, http.StatusConflict, map[string]string{"error": "creating an autonomous grant needs confirm: true", "reason": "confirm-raise"})
		return
	}
	if b.SessionID == "" || !validSessionID(b.SessionID) {
		http.Error(w, "session_id is required", http.StatusBadRequest)
		return
	}
	if !s.claim(w, r, authz.AgentsRun, resSession, b.SessionID) {
		return
	}
	// The workspace is one of the server's, resolved here to its folder
	// (never a client-supplied path): the run works there and a file
	// automation watches there. A run's own workspace is resolved the same
	// way, so the grant and the run agree.
	if b.Workspace != "" {
		if s.workspaces == nil {
			http.Error(w, "workspaces not available", http.StatusBadRequest)
			return
		}
		dir, err := s.workspaces.Resolve(b.Workspace)
		if err != nil || dir == "" {
			http.Error(w, "unknown workspace", http.StatusBadRequest)
			return
		}
		b.Workspace = dir
	}
	window := time.Duration(b.Minutes) * time.Minute
	if b.Level == agentevents.LevelL4 {
		window = time.Duration(b.Days) * 24 * time.Hour
	}
	greq := autonomy.GrantRequest{Grant: agentevents.Grant{
		Level: b.Level, SessionID: b.SessionID, PrincipalID: who, Task: b.Task, Workspace: b.Workspace,
		Operations: b.Operations, Commands: b.Commands, Network: b.Network, TokenBudget: b.TokenBudget,
		MaxSteps: b.MaxSteps, MaxDepth: b.MaxDepth, MaxFanout: b.MaxFanout, Check: b.Check,
	}, Window: window, IntervalMin: b.Interval, MaxRetries: b.MaxRetries, EventSource: b.EventSource, Watch: b.Watch, Cron: b.Cron}
	if b.DryRun {
		if err := autonomy.Validate(greq, knownTool); err != nil {
			s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error(), "reason": "grant-rejected"})
			return
		}
		g := greq.Grant
		g.ExpiresAt = time.Now().Add(window)
		s.writeJSON(w, http.StatusOK, map[string]any{"dry_run": true, "grant": g, "capabilities": agents.DescribeLevel(g.Level, agentevents.ModeOperate, &g)})
		return
	}
	if err := autonomy.Validate(greq, knownTool); err != nil {
		s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error(), "reason": "grant-rejected"})
		return
	}
	// An L3/L4 grant lets work run unattended: created only by a person at
	// the PC (the dashboard's session on this machine), never by an API key
	// from anywhere (E3 review F4). The preview (dry run) is not gated.
	if s.atPC(r) != nil {
		s.deny(w, r, http.StatusForbidden, authz.AgentsRun, "grant-at-the-pc-only", who)
		return
	}
	// The grant lets work run unattended: its audit record first, or no grant
	// (D19; E3 review F7).
	if !s.requireAudit(w, r, "autonomy.grant.create.intent", "session:"+greq.SessionID, map[string]any{"level": greq.Level}) {
		return
	}
	rec, err := s.autonomy.CreateGrant(greq, who, knownTool)
	if err != nil {
		s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error(), "reason": "grant-rejected"})
		return
	}
	s.audit(who, "autonomy.grant.created", "grant:"+rec.ID, map[string]any{
		"level": rec.Level, "session": rec.SessionID, "operations": rec.Operations, "commands": len(rec.Commands),
		"workspace": rec.Workspace, "network": rec.Network, "token_budget": rec.TokenBudget, "max_steps": rec.MaxSteps,
		"max_depth": rec.MaxDepth, "max_fanout": rec.MaxFanout, "expires_at": rec.ExpiresAt, "interval_minutes": rec.IntervalMin,
		"cron": rec.Cron, "trigger": rec.Trigger, "task_hash": rec.TaskHash,
	})
	body := map[string]any{"grant": rec, "capabilities": agents.DescribeLevel(rec.Level, agentevents.ModeOperate, &rec.Grant)}
	if rec.Trigger == "webhook" {
		// The token is shown this once; only its hash is kept.
		body["webhook"] = map[string]string{"url": "/api/autonomy/hooks/" + rec.ID, "header": "X-Gubern-Hook-Token", "token": rec.HookToken}
	}
	s.writeJSON(w, http.StatusCreated, body)
}

// handleGrantsList serves GET /api/autonomy/grants: the caller's grants.
func (s *Server) handleGrantsList(w http.ResponseWriter, r *http.Request) {
	if s.autonomy == nil {
		s.writeJSON(w, http.StatusOK, map[string]any{"grants": []autonomy.Record{}})
		return
	}
	list, err := s.autonomy.Grants(principalID(r))
	if err != nil {
		http.Error(w, "listing grants failed", http.StatusInternalServerError)
		return
	}
	type item struct {
		autonomy.Record
		State string `json:"state"`
		// NextRuns are a cron automation's next three fire times.
		NextRuns []time.Time `json:"next_runs,omitempty"`
	}
	out := []item{}
	now := time.Now()
	for _, g := range list {
		g.HookToken = ""
		it := item{Record: g, State: g.State(now)}
		if g.Cron != "" && it.State == "active" {
			it.NextRuns = autonomy.NextFires(g.Cron, now, 3)
		}
		out = append(out, it)
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"grants": out})
}

// handleGrantRevoke serves DELETE /api/autonomy/grants/{id}. Revoking only
// narrows authority, so the grant's owner may revoke from any device; the
// change takes effect at the running run's next step.
func (s *Server) handleGrantRevoke(w http.ResponseWriter, r *http.Request) {
	if s.autonomy == nil {
		http.Error(w, "autonomy grants are not available on this server", http.StatusServiceUnavailable)
		return
	}
	who := principalID(r)
	g, err := s.autonomy.GetGrant(r.PathValue("id"))
	if err != nil || (g.PrincipalID != who && !s.canAccess(r, authz.SystemManage, "system", "")) {
		http.Error(w, "grant not found", http.StatusNotFound)
		return
	}
	rec, err := s.autonomy.Revoke(g.ID, who)
	if err != nil {
		http.Error(w, "revoking failed", http.StatusInternalServerError)
		return
	}
	s.audit(who, "autonomy.grant.revoked", "grant:"+g.ID, map[string]any{"level": g.Level, "device": deviceFrom(r.Context())})
	s.writeJSON(w, http.StatusOK, map[string]any{"grant": rec, "state": rec.State(time.Now())})
}

// handleGrantRenew serves POST /api/autonomy/grants/{id}/renew {"days"}: an
// L4 schedule's owner, at the computer, extends it (30 days at most).
func (s *Server) handleGrantRenew(w http.ResponseWriter, r *http.Request) {
	if s.autonomy == nil {
		http.Error(w, "autonomy grants are not available on this server", http.StatusServiceUnavailable)
		return
	}
	who := principalID(r)
	if deviceFrom(r.Context()) != "" {
		s.deny(w, r, http.StatusForbidden, authz.AgentsRun, "renew-at-the-pc-only", who)
		return
	}
	g, err := s.autonomy.GetGrant(r.PathValue("id"))
	if err != nil || g.PrincipalID != who {
		http.Error(w, "grant not found", http.StatusNotFound)
		return
	}
	var b struct {
		Days int `json:"days"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&b)
	// Renewing keeps unattended work going: like creating a grant, only a
	// person at the PC, with the audit record written first (E3 round 2,
	// R2-3).
	if s.atPC(r) != nil {
		s.deny(w, r, http.StatusForbidden, authz.AgentsRun, "renew-at-the-pc-only", who)
		return
	}
	if !s.requireAudit(w, r, "autonomy.grant.renew.intent", "grant:"+g.ID, map[string]any{"days": b.Days}) {
		return
	}
	rec, err := s.autonomy.Renew(g.ID, time.Duration(b.Days)*24*time.Hour)
	if err != nil {
		s.writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	s.audit(who, "autonomy.grant.renewed", "grant:"+g.ID, map[string]any{"expires_at": rec.ExpiresAt})
	s.writeJSON(w, http.StatusOK, map[string]any{"grant": rec})
}
