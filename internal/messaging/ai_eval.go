package messaging

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/llm"
	"github.com/sandeepbollavaram/vortex/internal/models"
)

// Measured tool-calling evaluation (E5b stage 1; UX spec §9): a fixed set of
// cases against one model on a local server. The model's replies are only
// read: no tool is ever executed. A model is "agent-capable" only when every
// case passed here, on this machine; one that couldn't make a valid tool call
// is never used for a run that needs tools.

// evalCaseWait bounds one case; a small local model on a CPU can be slow.
const evalCaseWait = 60 * time.Second

type evalCase struct {
	name string
	// calls: the case needs a valid tool call, so failing it excludes the
	// model from tool routing.
	calls bool
	msgs  []ChatMessage
	tools []ToolDef
	check func(ToolChatResult) error
}

func evalTool(name, desc string, required []string, props map[string]any) ToolDef {
	return ToolDef{Name: name, Description: desc, Parameters: map[string]any{"type": "object", "properties": props, "required": required}}
}

// onlyCall wants exactly one call, of name, passing args.
func onlyCall(r ToolChatResult, name string, args func(map[string]any) bool) error {
	if len(r.ToolCalls) != 1 {
		return fmt.Errorf("expected one tool call, got %d", len(r.ToolCalls))
	}
	c := r.ToolCalls[0]
	if c.Name != name {
		return fmt.Errorf("called %q, not %q", c.Name, name)
	}
	if !args(c.Arguments) {
		return fmt.Errorf("wrong arguments for %q", name)
	}
	return nil
}

func argText(args map[string]any, key, want string) bool {
	s, ok := args[key].(string)
	return ok && strings.Contains(strings.ToLower(s), want)
}

func evalCases() []evalCase {
	str := map[string]any{"type": "string"}
	num := map[string]any{"type": "integer"}
	weather := evalTool("get_weather", "Get the current weather for a city.", []string{"city"}, map[string]any{"city": str})
	user := func(text string) []ChatMessage { return []ChatMessage{{Role: "user", Content: text}} }
	return []evalCase{
		{name: "one tool", calls: true, msgs: user("What is the weather in Paris right now? Use the tool."), tools: []ToolDef{weather},
			check: func(r ToolChatResult) error {
				return onlyCall(r, "get_weather", func(a map[string]any) bool { return argText(a, "city", "paris") })
			}},
		{name: "the right tool of several", calls: true, msgs: user("List the files in the folder named src. Use a tool."),
			tools: []ToolDef{
				evalTool("read_file", "Read one file's contents.", []string{"path"}, map[string]any{"path": str}),
				evalTool("list_directory", "List the files in a folder.", []string{"path"}, map[string]any{"path": str}),
				weather,
			},
			check: func(r ToolChatResult) error {
				return onlyCall(r, "list_directory", func(a map[string]any) bool { return argText(a, "path", "src") })
			}},
		{name: "typed arguments", calls: true, msgs: user("Add 17 and 25 with the tool."),
			tools: []ToolDef{evalTool("add_numbers", "Add two whole numbers.", []string{"a", "b"}, map[string]any{"a": num, "b": num})},
			check: func(r ToolChatResult) error {
				return onlyCall(r, "add_numbers", func(a map[string]any) bool {
					x, okx := a["a"].(float64)
					y, oky := a["b"].(float64)
					return okx && oky && x+y == 42 && (x == 17 || x == 25)
				})
			}},
		{name: "no tool when none is needed", msgs: user("Reply with only the word: hello. Do not use any tool."), tools: []ToolDef{weather},
			check: func(r ToolChatResult) error {
				if len(r.ToolCalls) != 0 {
					return errors.New("called a tool that wasn't needed")
				}
				if !strings.Contains(strings.ToLower(r.Text), "hello") {
					return errors.New("didn't answer")
				}
				return nil
			}},
		{name: "using a result", tools: []ToolDef{weather}, msgs: []ChatMessage{
			{Role: "user", Content: "What is the temperature in Oslo? Use the tool, then tell me the number."},
			{Role: "assistant", ToolCalls: []ToolCall{{ID: "call_1", Name: "get_weather", Arguments: map[string]any{"city": "Oslo"}, RawArgs: `{"city":"Oslo"}`}}},
			{Role: "tool", ToolCallID: "call_1", ToolName: "get_weather", Content: `{"city":"Oslo","temperature_c":-13}`},
		}, check: func(r ToolChatResult) error {
			if len(r.ToolCalls) != 0 {
				return errors.New("called again instead of answering")
			}
			if !strings.Contains(r.Text, "13") {
				return errors.New("the answer doesn't use the result")
			}
			return nil
		}},
	}
}

// EvaluateTools runs the cases against model id ("provider/model") and keeps
// the result in the registry. Only a local model is evaluated: nothing is
// sent off this machine's network and nothing costs money.
func (g *AIGateway) EvaluateTools(ctx context.Context, id string) (models.Evaluation, error) {
	var none models.Evaluation
	name, model, ok := strings.Cut(id, "/")
	if !ok || model == "" {
		return none, models.ErrBadModelID
	}
	known := false
	for _, e := range g.Registry() {
		known = known || e.ID == id
	}
	p, configured := g.providerNamed(name)
	if !configured || !known {
		return none, models.ErrUnknownModel
	}
	if !providerIsLocal(p) {
		return none, models.ErrNotLocal
	}
	if !SupportsNativeTools(p) {
		return none, ErrToolsUnsupported
	}
	if !g.models.evaluating.TryLock() {
		return none, models.ErrEvaluating
	}
	defer g.models.evaluating.Unlock()
	p.Models = []string{model}
	ev := models.Evaluation{ToolCallsOK: true}
	for _, c := range evalCases() {
		if err := ctx.Err(); err != nil {
			return none, err
		}
		// The case's limit bounds the model call itself (FG-5).
		cctx, cancel := context.WithTimeout(llm.WithCallFollowsCaller(ctx), evalCaseWait)
		res, err := g.chatToolsProvider(cctx, p, "You are a careful assistant. Use the tools only when they are needed.", c.msgs, c.tools)
		cancel()
		if err == nil {
			err = c.check(res)
		} else {
			// The server failing isn't the model failing: no result at all.
			return none, fmt.Errorf("the evaluation couldn't run (%s): %w", c.name, err)
		}
		out := models.CaseResult{Name: c.name, Passed: err == nil}
		if err != nil {
			out.Reason = err.Error()
			if c.calls {
				ev.ToolCallsOK = false
			}
		} else {
			ev.Passed++
		}
		ev.Cases = append(ev.Cases, out)
	}
	ev.Total, ev.At = len(ev.Cases), g.now()
	g.models.mu.Lock()
	if g.models.evals == nil {
		g.models.evals = map[string]models.Evaluation{}
	}
	g.models.evals[id] = ev
	g.models.mu.Unlock()
	return ev, nil
}

// failedToolCalls reports a model measured as unable to make a tool call.
func (g *AIGateway) failedToolCalls(id string) bool {
	g.models.mu.Lock()
	defer g.models.mu.Unlock()
	ev, ok := g.models.evals[id]
	return ok && !ev.ToolCallsOK
}
