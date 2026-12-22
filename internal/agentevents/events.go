// Package agentevents defines the structured events an agent run emits for
// clients that render it (the dashboard, the mobile app): tool steps,
// approval requests and decisions, questions and status. It has no
// dependencies so both internal/agents (producer) and internal/api (SSE
// transport) can import it without a cycle.
//
// Events travel alongside the existing text stream; they never replace it, so
// the TUI and scripts that parse text lines keep working unchanged.
package agentevents

import (
	"context"
	"time"
	"unicode/utf8"
)

// Type names an event. Values are part of the public SSE contract
// (docs/design/dashboard-mobile-plan.md §2.1); never rename one.
type Type string

const (
	// Text is a chunk of the agent's reply. In events mode it travels on the
	// same ordered channel as the other events.
	Text             Type = "text"
	ToolStart        Type = "tool_start"
	ToolEnd          Type = "tool_end"
	ApprovalRequired Type = "approval_required"
	ApprovalDecided  Type = "approval_decided"
	Status           Type = "status"
	// Run lifecycle (milestone D event log).
	RunStarted  Type = "run_started"
	RunFinished Type = "run_finished"
	// SkillActivated: the agent read a catalogued skill (Phase 2). Label
	// is the skill name; SkillHash pins which SKILL.md it read.
	SkillActivated Type = "skill_activated"
	// Run state machine (Phase 3). RunStatus marks a live transition
	// (Status: running, waiting_approval, verifying). CheckResult is one
	// completion-check attempt (Label: the command, Status: passed or
	// failed, Output: an excerpt). RunOutcome is how the run itself ended
	// (Status: completed, partial, done or failed; Text: why), which the
	// log records as the run's final status.
	RunStatus   Type = "run_status"
	CheckResult Type = "check_result"
	RunOutcome  Type = "run_outcome"
	// CheckpointCreated: the workspace was snapshotted (Phase 4). Label is
	// what changed it, Status the step number, Text the commit.
	CheckpointCreated Type = "checkpoint_created"
	// BrowserStep: an agent visited a page (Phase 5, O). Label is the final
	// URL, Text the title, Image a JPEG screenshot data URL, Output what was
	// blocked.
	BrowserStep Type = "browser_step"
	// ToolOutput: a chunk of a running command's output (live terminal),
	// sent while the step runs; Text is the new output. tool_end still
	// carries the final excerpt.
	ToolOutput Type = "tool_output"
	// Model turns (R3 step 5). ModelTurnStarted is sent before the loop asks
	// the model for its next step (Turn). ModelTurnFinished follows the
	// answer: Label is "provider/model", Status the stop reason ("tool_calls",
	// "end", or "error"), Tokens what the provider reported for the turn.
	// PlanProposed carries what the model proposed this turn before the
	// decision point has judged any of it: Label lists the tool calls in
	// order, Text the model's own words (capped). Proposed is not approved:
	// every call still goes through mode, policy and approval.
	ModelTurnStarted  Type = "model_turn_started"
	ModelTurnFinished Type = "model_turn_finished"
	PlanProposed      Type = "plan_proposed"
	// ContextCompiled describes how a turn's prompt was built (memory
	// engine M1, G-MEM-8): its tiers, sizes and why each is included.
	// Structure only, never content (owner Option 3), so it is stored as is.
	ContextCompiled Type = "context_compiled"
	// ReadOnlyNotice ends every read-only run. It is the server's statement,
	// not the model's: nothing was changed (the run was offered read tools
	// only), whatever the model's text said. Text is that statement. Status
	// "change": a change was asked for or claimed, so clients offer the person
	// a way to allow changes (which they confirm themselves); "info": a plain
	// question, shown quietly.
	ReadOnlyNotice Type = "read_only_notice"
)

// ContextInfo is a compiled prompt's structure (context_compiled).
type ContextInfo struct {
	Tiers    []ContextTier `json:"tiers"`
	Tokens   int           `json:"tokens"`
	Budget   int           `json:"budget"`
	Pressure float64       `json:"pressure"`
	// Ledger counts the run ledger's entries by status.
	Ledger map[string]int `json:"ledger,omitempty"`
	// Window is the context window this turn was compiled for (0:
	// unknown); Model is the "provider/model" that answered the previous
	// turn. Switch says, when either changed since the previous turn, what
	// changed (G-MEM-4): names and numbers only, never content.
	Window int    `json:"window,omitempty"`
	Model  string `json:"model,omitempty"`
	Switch string `json:"switch,omitempty"`
}

// ContextTier is one tier of a compiled prompt.
type ContextTier struct {
	N        int    `json:"tier"`
	Name     string `json:"name"`
	Messages int    `json:"messages"`
	Tokens   int    `json:"tokens"`
	Dropped  int    `json:"dropped,omitempty"`
	Why      string `json:"why"`
}

// MaxImage caps an event's screenshot; a larger one is dropped.
const MaxImage = 300 << 10

// MaxOutput caps a tool_end output excerpt so one event stays small; the full
// output remains in the text stream and the session history.
const MaxOutput = 4096

// Pending describes an action waiting for a human decision.
type Pending struct {
	SessionID string `json:"session_id"`
	ActionID  string `json:"action_id"`
	// ActionHash is the full SHA-256 of the canonical action (milestone B).
	// A decision that names it applies only to exactly this action.
	ActionHash  string    `json:"action_hash,omitempty"`
	Tool        string    `json:"tool"`
	Risk        string    `json:"risk"`
	Description string    `json:"description"`
	Command     string    `json:"command,omitempty"`
	Preview     string    `json:"preview,omitempty"`
	Workspace   string    `json:"workspace,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	ExpiresAt   time.Time `json:"expires_at"`
	// HumanRequired: only a person may decide it; auto-approve can't
	// (the mandatory escalation after external content, R3 G-18).
	HumanRequired bool `json:"human_required,omitempty"`
	// RecordDescription is what records keep instead of Description,
	// Command and Preview, for actions whose card shows typed values or page
	// content (the browser): the person sees the card, records don't keep it
	// (owner decision 2026-11-17, doc 38 §13.14).
	RecordDescription string `json:"record_description,omitempty"`
}

// Withheld describes content a stored event doesn't keep: which field, how
// long it was, and (for content long enough that a hash can't be guessed
// back) its SHA-256. Live viewers saw the content; the store keeps only this.
type Withheld struct {
	Field  string `json:"field"`
	Bytes  int    `json:"bytes"`
	SHA256 string `json:"sha256,omitempty"`
}

// MinHashed is the shortest content whose hash a stored event keeps: a hash
// of a short value (a one-time code, a PIN) could be brute-forced back.
const MinHashed = 64

// Event is one structured step of an agent run.
type Event struct {
	Type Type `json:"type"`
	// RunID and Seq identify the event in the persisted log: Seq increases
	// by one per event within a run and is the SSE event id.
	RunID     string `json:"run_id,omitempty"`
	Seq       int64  `json:"seq,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	// StepID pairs a tool_start with its tool_end.
	StepID     string   `json:"step_id,omitempty"`
	Tool       string   `json:"tool,omitempty"`
	Label      string   `json:"label,omitempty"`
	Status     string   `json:"status,omitempty"` // tool_end: "ok" | "failed"; approval_decided: "approved" | "rejected"
	DurationMs int64    `json:"duration_ms,omitempty"`
	Output     string   `json:"output,omitempty"`
	Approval   *Pending `json:"approval,omitempty"`
	DecidedVia string   `json:"decided_via,omitempty"`
	DecidedBy  string   `json:"decided_by,omitempty"`
	Text       string   `json:"text,omitempty"`
	SkillHash  string   `json:"skill_hash,omitempty"`
	// Image is a screenshot data URL (browser_step). Not redacted: it is a
	// picture of a page the agent was approved to open.
	Image string `json:"image,omitempty"`
	// Browser describes a browser_step: session, action, origin, approval
	// and result.
	Browser *BrowserInfo `json:"browser,omitempty"`
	// Turn and Tokens describe a model turn (model_turn_*, plan_proposed).
	Turn   int `json:"turn,omitempty"`
	Tokens int `json:"tokens,omitempty"`
	// Context is a context_compiled event's prompt structure.
	Context *ContextInfo `json:"context,omitempty"`
	// ChildRunID and ParentRunID are set on every event of a child run
	// (R3 G-2), so one stream carries the whole run tree.
	ChildRunID  string `json:"child_run_id,omitempty"`
	ParentRunID string `json:"parent_run_id,omitempty"`
	// Withheld lists what the stored copy of this event doesn't keep (see
	// ForStorage). Empty on live events.
	Withheld []Withheld `json:"withheld,omitempty"`
	At       int64      `json:"at"` // unix milliseconds
}

// Sink receives events. Implementations must not block for long: they run on
// the agent's goroutine.
type Sink func(Event)

type ctxKey struct{}

// WithSink returns ctx carrying sink. A nil sink returns ctx unchanged.
func WithSink(ctx context.Context, sink Sink) context.Context {
	if sink == nil {
		return ctx
	}
	return context.WithValue(ctx, ctxKey{}, sink)
}

// SinkFrom returns the sink carried by ctx, or nil.
func SinkFrom(ctx context.Context) Sink {
	s, _ := ctx.Value(ctxKey{}).(Sink)
	return s
}

// Emit sends ev to the sink in ctx, stamping the time. It is a no-op when ctx
// carries no sink, so producers can call it unconditionally.
func Emit(ctx context.Context, ev Event) {
	sink := SinkFrom(ctx)
	if sink == nil {
		return
	}
	if ev.At == 0 {
		ev.At = time.Now().UnixMilli()
	}
	if cr, ok := ChildRunFrom(ctx); ok {
		if ev.ChildRunID == "" {
			ev.ChildRunID = cr.ID
		}
		if ev.ParentRunID == "" {
			ev.ParentRunID = cr.ParentID
		}
	}
	ev.Output = Truncate(ev.Output, MaxOutput)
	if len(ev.Image) > MaxImage {
		ev.Image = ""
	}
	sink(ev)
}

// Truncate shortens s to at most n bytes without splitting a UTF-8 sequence,
// marking the cut.
func Truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}
