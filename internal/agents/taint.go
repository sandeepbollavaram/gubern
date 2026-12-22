package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/approvals"
)

// Untrusted-content escalation (decision D12, prompt-injection defences;
// R3 G-18). Once a run has read external content (a web page, a search, a
// third-party MCP server's answer), that content may carry instructions
// aimed at the agent. From then on, every consequential action of the run
// goes to a person for approval, even one that would otherwise run without
// asking (Auto Mode in the trusted root, the team's trusted tools). Runs that
// already ask for everything are unchanged.
//
// This is a mitigation, not a guarantee: content is still read, and an
// approval is only as good as the person's review of what is shown. It is
// never presented as prompt-injection-proof.

// externalSourceTools are the tools whose results come from outside the
// machine and its workspace.
var externalSourceTools = map[string]bool{
	"web_fetch": true,
	"browse":    true,
	"research":  true,
	"http_get":  true,
	// The pipeline fetches a URL the request names (cmd buildPipeline), so
	// its result is external content too (sixth E3 review, R6-5).
	"run_pipeline": true,
	// Output from another machine (E10).
	"node_run": true,
}

// readsExternalContent reports whether a tool's result is external content.
// Every MCP connector tool counts: its server is third-party code.
func readsExternalContent(tool string) bool {
	// Every browser tool returns page content (snapshots, the page after an
	// action): web content, so external.
	return externalSourceTools[tool] || strings.HasPrefix(tool, "mcp__") || strings.HasPrefix(tool, "browser_")
}

// taintMark is one run's taint (G-18). It is shared down and up a run
// tree: a child run starts tainted when its parent (or an earlier sibling)
// is, and a child that reads external content taints its parent, whose
// next action may be built from the child's answer. A run can never shed
// a taint it was given.
type taintMark struct {
	on     atomic.Bool
	parent *taintMark
}

type taintKey struct{}

// newTaintMark makes the mark for a run started with ctx: tainted already
// when the run that started it is.
func newTaintMark(ctx context.Context) *taintMark {
	m := &taintMark{parent: taintMarkFrom(ctx)}
	if m.parent.get() {
		m.on.Store(true)
	}
	return m
}

// set taints the run and every run above it.
func (m *taintMark) set() {
	for p := m; p != nil; p = p.parent {
		p.on.Store(true)
	}
}

// get reports the taint (false for nil). A run is tainted when it or any
// run above it is: a sibling running in parallel that reads external
// content taints their shared parent, and with it every run below.
func (m *taintMark) get() bool {
	for p := m; p != nil; p = p.parent {
		if p.on.Load() {
			return true
		}
	}
	return false
}

func withTaintMark(ctx context.Context, m *taintMark) context.Context {
	return context.WithValue(ctx, taintKey{}, m)
}

func taintMarkFrom(ctx context.Context) *taintMark {
	m, _ := ctx.Value(taintKey{}).(*taintMark)
	return m
}

// taintedRequest is the approval asked for a consequential call made after
// the run read external content. Only a person may decide it: the owner's
// auto-approve is refused by the approval service itself.
func taintedRequest(tool string, params map[string]any) ApprovalRequest {
	const why = " (asked because content from outside may steer the agent)"
	return ApprovalRequest{
		HumanRequired: true,
		Tool:          tool,
		Description:   "after reading external content, run " + tool + describeParams(params) + why,
		// Records keep the arguments of browser and connector tools by
		// length only (doc 38 §13.16 R9-1).
		AuditDescription: recordDescription(tool, "after reading external content, run "+tool, params, why),
		// The person decides on every argument in full (doc 38 §13.17 R10-1);
		// askThenRun refuses a card too large to show whole.
		Preview: fullArgs(params),
		Params:  params,
	}
}

// recordDescription is what records keep of a generic request for an
// observing tool (browser or connector): its arguments withheld. Other
// tools: "" (records use the description).
func recordDescription(tool, head string, params map[string]any, tail string) string {
	if !agentevents.ObservingTool(tool) {
		return ""
	}
	return head + describeParams(withholdArgsFor(tool, params)) + tail
}

// fullArgs shows every argument of a call in full, sorted by name, for the
// approval card of a generic request (never shortened: a person approves
// what runs).
func fullArgs(params map[string]any) string {
	keys := make([]string, 0, len(params))
	for k := range params {
		if k != "session_id" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		v := fmt.Sprint(params[k])
		if s, ok := params[k].(string); ok {
			v = s
		} else if raw, err := json.Marshal(params[k]); err == nil {
			v = string(raw)
		}
		if strings.Contains(v, "\n") {
			fmt.Fprintf(&b, "%s:\n%s\n", k, v)
		} else {
			fmt.Fprintf(&b, "%s: %s\n", k, v)
		}
	}
	return b.String()
}

// cardTooLarge reports a request whose card, as a client shows it (the
// action approvalAction builds, escaped), is larger than the smallest
// client shows whole (doc 38 §13.19 R12-8).
func cardTooLarge(req ApprovalRequest) bool {
	a := approvalAction(req.Tool, req.Params, req)
	n := len(approvals.VisibleText(a.Description)) + len(approvals.VisibleText(a.Command)) + len(approvals.VisibleText(a.Preview))
	return n > MaxCardBytes
}

// MaxCardBytes and ErrCardTooLarge are the approvals service's card rule
// (a card too large to show whole is refused, never cut).
const MaxCardBytes = approvals.MaxCardBytes

// ErrCardTooLarge: an approval card too large to show whole.
var ErrCardTooLarge = approvals.ErrCardTooLarge

// visibleCard shows hidden characters as escapes (approvals.VisibleText),
// so the card a person reads is what runs (doc 38 §13.18–13.19). The
// action's parameters are unchanged.
func visibleCard(req ApprovalRequest) ApprovalRequest {
	req.Description, req.Command, req.Preview = approvals.VisibleText(req.Description), approvals.VisibleText(req.Command), approvals.VisibleText(req.Preview)
	return req
}

func visibleText(s string) string { return approvals.VisibleText(s) }
