package agents

import (
	"context"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// fakePreparer is a tool that prepares its own bound approval (as the
// browser does). It records what it ran with.
type fakePreparer struct{ ran []map[string]any }

func (f *fakePreparer) Name() string        { return "browser_click" }
func (f *fakePreparer) Description() string { return "click" }
func (f *fakePreparer) Spec() ToolSpec {
	return ToolSpec{Name: "browser_click", Description: "click", Risk: RiskExec, SideEffect: true,
		Parameters: obj([]string{"x"}, map[string]any{"x": str("x")})}
}
func (f *fakePreparer) req(params map[string]any) ApprovalRequest {
	bound := map[string]any{"bound": "element-fingerprint"}
	for k, v := range params {
		bound[k] = v
	}
	return ApprovalRequest{Tool: "browser_click", Description: "PREVIEW: click the Buy button", Params: bound, RiskLevel: RiskMedium}
}
func (f *fakePreparer) Execute(_ context.Context, params map[string]any) (any, error) {
	return nil, &ApprovalError{Request: f.req(params)}
}
func (f *fakePreparer) PrepareApproval(_ context.Context, params map[string]any) (ApprovalRequest, error) {
	return f.req(params), nil
}
func (f *fakePreparer) ExecuteApproved(_ context.Context, params map[string]any) (any, error) {
	f.ran = append(f.ran, params)
	return "clicked", nil
}

func preparerRegistry(t *testing.T) (*ToolRegistry, *fakePreparer) {
	t.Helper()
	reg := NewToolRegistry()
	fp := &fakePreparer{}
	_ = reg.Register(fp)
	_ = reg.Register(fakeBrowse{})
	return reg, fp
}

// Main path: the tool's own request is asked, and what runs is that
// request's (bound) parameters.
func TestPreparer_RunsTheApprovedBinding(t *testing.T) {
	reg, fp := preparerRegistry(t)
	var asked []ApprovalRequest
	m := &scriptedModel{replies: []llm.ToolChatResult{call("c1", "browser_click", map[string]any{"x": "1"}), {Text: "done"}}}
	RunLoop(context.Background(), LoopConfig{Model: m, Tools: reg, Session: "s",
		Approval: func(_ context.Context, r ApprovalRequest) bool { asked = append(asked, r); return true }}, "click")
	if len(asked) != 1 || !strings.Contains(asked[0].Description, "PREVIEW") {
		t.Fatalf("asked %+v", asked)
	}
	if len(fp.ran) != 1 || fp.ran[0]["bound"] != "element-fingerprint" {
		t.Fatalf("ran with %v", fp.ran)
	}
}

// After untrusted content (G-18): the person sees the tool's own preview, is
// required (no auto-approve), and the bound parameters run.
func TestPreparer_AfterExternalContentAsksWithItsOwnPreview(t *testing.T) {
	for _, approve := range []bool{false, true} {
		reg, fp := preparerRegistry(t)
		var asked []ApprovalRequest
		m := &scriptedModel{replies: []llm.ToolChatResult{
			call("c1", "browse", map[string]any{"url": "https://example.com"}),
			call("c2", "browser_click", map[string]any{"x": "1"}), {Text: "done"},
		}}
		RunLoop(context.Background(), LoopConfig{Model: m, Tools: reg, Session: "s",
			Approval: func(_ context.Context, r ApprovalRequest) bool { asked = append(asked, r); return approve }}, "click")
		if len(asked) != 1 || !asked[0].HumanRequired || !strings.Contains(asked[0].Description, "PREVIEW") {
			t.Fatalf("approve=%v asked %+v", approve, asked)
		}
		if approve != (len(fp.ran) == 1) {
			t.Fatalf("approve=%v ran %d times", approve, len(fp.ran))
		}
		if approve && fp.ran[0]["bound"] != "element-fingerprint" {
			t.Fatal("ran without the binding")
		}
	}
}

// Inside an L3 envelope the browser action is never run without asking.
func TestPreparer_EnvelopeNeverSkipsTheApproval(t *testing.T) {
	reg, fp := preparerRegistry(t)
	var asked []ApprovalRequest
	ctx := grantCtx("L3", l3Grant("browser_click"), &checker{})
	m := &scriptedModel{replies: []llm.ToolChatResult{call("c1", "browser_click", map[string]any{"x": "1"}), {Text: "done"}}}
	RunLoop(ctx, LoopConfig{Model: m, Tools: reg, Session: "s",
		Approval: func(_ context.Context, r ApprovalRequest) bool { asked = append(asked, r); return false }}, "click")
	if len(asked) != 1 || !asked[0].HumanRequired {
		t.Fatalf("asked %+v", asked)
	}
	if len(fp.ran) != 0 {
		t.Fatal("ran inside the envelope without approval")
	}
}

// The emergency stop runs its hooks (the browser runtime closes every
// session from one).
func TestHalt_RunsHooks(t *testing.T) {
	c, _ := agentCoord(t, toolGateway{&scriptedModel{}}, func(context.Context, ApprovalRequest) bool { return true })
	var got string
	c.OnHalt(func(reason string) { got = reason })
	if err := c.Halt("owner", "runaway agent"); err != nil {
		t.Fatal(err)
	}
	if got != "runaway agent" {
		t.Fatalf("hook got %q", got)
	}
}
