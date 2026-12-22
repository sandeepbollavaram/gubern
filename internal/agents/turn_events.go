package agents

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// maxPlanText caps the model's own words carried by a plan_proposed event.
const maxPlanText = 1024

// emitModelTurn reports one finished model turn (R3 step 5): a
// model_turn_finished event, then, when the model proposed tool calls, a
// plan_proposed event naming them in order. Nothing here decides anything:
// each proposed call still goes through mode, policy and approval.
func emitModelTurn(ctx context.Context, session string, turn int, started time.Time, reply llm.ToolChatResult, err error) {
	stop := reply.Stop
	switch {
	case err != nil:
		stop = "error"
	case stop == "" && len(reply.ToolCalls) > 0:
		stop = "tool_calls"
	case stop == "":
		stop = "end"
	}
	model := reply.Model
	if reply.Provider != "" {
		model = reply.Provider + "/" + reply.Model
	}
	agentevents.Emit(ctx, agentevents.Event{
		Type: agentevents.ModelTurnFinished, SessionID: session, Turn: turn,
		Label: model, Status: stop, Tokens: reply.Tokens,
		DurationMs: time.Since(started).Milliseconds(),
	})
	if err != nil || len(reply.ToolCalls) == 0 {
		return
	}
	names := make([]string, 0, len(reply.ToolCalls))
	for _, c := range reply.ToolCalls {
		names = append(names, c.Name)
	}
	agentevents.Emit(ctx, agentevents.Event{
		Type: agentevents.PlanProposed, SessionID: session, Turn: turn,
		Label: strings.Join(names, ", "), Text: capText(reply.Text, maxPlanText),
	})
}

// capText shortens s to at most n bytes on a rune boundary, marking the cut.
func capText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + " …"
}
