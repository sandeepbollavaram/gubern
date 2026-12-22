package agents

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// BR-M2: text a model tries to type never reaches the audit log, the
// tool-start line or the approval records — refused or approved. Only the
// approval shown to the person carries it.

const canary = "CANARY-pw-7f3a9c-DO-NOT-LOG"

type recAudit struct {
	mu   sync.Mutex
	recs []string
}

func (a *recAudit) Append(_ context.Context, actor, action, resource string, detail map[string]any) error {
	b, _ := json.Marshal(detail)
	a.mu.Lock()
	a.recs = append(a.recs, actor+"|"+action+"|"+resource+"|"+string(b))
	a.mu.Unlock()
	return nil
}

// typeTool refuses fields named "password" at preparation (as the browser
// does for sensitive fields) and otherwise asks with the exact text shown.
type typeTool struct{ ran int }

func (*typeTool) Name() string        { return "browser_type" }
func (*typeTool) Description() string { return "type" }
func (*typeTool) Spec() ToolSpec {
	return ToolSpec{Name: "browser_type", Description: "type", Risk: RiskExec, SideEffect: true, HumanOnly: true, RedactParams: []string{"text"},
		Parameters: obj([]string{"text", "field"}, map[string]any{"text": str("t"), "field": str("f")})}
}
func (t *typeTool) PrepareApproval(_ context.Context, p map[string]any) (ApprovalRequest, error) {
	if p["field"] == "password" {
		return ApprovalRequest{}, errors.New("browser: typing into password fields isn't allowed")
	}
	return ApprovalRequest{Tool: "browser_type", Description: "type " + p["text"].(string), AuditDescription: "type 27 characters",
		Preview: "Exact text: " + p["text"].(string), Params: map[string]any{"text": p["text"], "field": p["field"], "bound": "b"}}, nil
}
func (t *typeTool) Execute(ctx context.Context, p map[string]any) (any, error) {
	r, err := t.PrepareApproval(ctx, p)
	if err != nil {
		return nil, err
	}
	return nil, &ApprovalError{Request: r}
}
func (t *typeTool) ExecuteApproved(context.Context, map[string]any) (any, error) {
	t.ran++
	return "typed", nil
}

func TestRedact_TypedTextNeverRecorded(t *testing.T) {
	for _, field := range []string{"password", "search"} {
		reg := NewToolRegistry()
		tt := &typeTool{}
		_ = reg.Register(tt)
		aud := &recAudit{}
		var events []string
		var mu sync.Mutex
		ctx := agentevents.WithSink(context.Background(), func(e agentevents.Event) {
			b, _ := json.Marshal(e)
			mu.Lock()
			events = append(events, string(b))
			mu.Unlock()
		})
		var shown []string
		m := &scriptedModel{replies: []llm.ToolChatResult{call("c1", "browser_type", map[string]any{"text": canary, "field": field}), {Text: "done"}}}
		RunLoop(ctx, LoopConfig{Model: m, Tools: reg, Session: "s", Audit: aud,
			Approval: func(_ context.Context, r ApprovalRequest) bool { shown = append(shown, r.Preview); return true }}, "type it")
		for _, r := range aud.recs {
			if strings.Contains(r, canary) {
				t.Fatalf("%s: the canary reached the audit log: %s", field, r)
			}
		}
		for _, e := range events {
			if strings.Contains(e, `"type":"tool_start"`) && strings.Contains(e, canary) {
				t.Fatalf("%s: the canary reached a tool-start event: %s", field, e)
			}
		}
		if field == "password" {
			if tt.ran != 0 || len(shown) != 0 {
				t.Fatal("a refused field was asked or typed")
			}
		} else if len(shown) != 1 || !strings.Contains(shown[0], canary) {
			t.Fatal("the person wasn't shown the exact text to approve")
		}
		if len(aud.recs) == 0 {
			t.Fatal("nothing was audited")
		}
	}
}
