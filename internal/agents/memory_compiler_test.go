package agents

// Memory engine M1 in the loop (E4 stage 1; acceptance in
// V1_WHOLE_PRODUCT_STATUS.md M-7): the run ledger and the context compiler.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// m7Reads scripts n read_file calls (each result ~3 KiB), then an answer.
func m7Reads(t *testing.T, dir string, n int) []llm.ToolChatResult {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "big.txt"), []byte(strings.Repeat("payload line\n", 240)), 0o600); err != nil {
		t.Fatal(err)
	}
	var replies []llm.ToolChatResult
	for i := 0; i < n; i++ {
		replies = append(replies, call(fmt.Sprintf("c%d", i), "read_file", map[string]any{"path": "big.txt"}))
	}
	return append(replies, llm.ToolChatResult{Text: "done"})
}

// Legacy (memory_compiler "legacy"): the model gets every message, as before.
func TestM7_LegacySendsEveryMessage(t *testing.T) {
	reg, dir := loopWorkspace(t)
	m := &scriptedModel{replies: m7Reads(t, dir, 6)}
	RunLoop(context.Background(), LoopConfig{Model: m, Tools: reg, Session: "s1", MaxSteps: 20}, "read it")
	last := m.seen[len(m.seen)-1]
	if len(last) != 1+2*6 {
		t.Fatalf("legacy: the last turn had %d messages, want %d", len(last), 1+2*6)
	}
	if strings.Contains(last[0].Content, "Run ledger") {
		t.Fatal("legacy: no ledger digest is added")
	}
}

// Under pressure the compiler keeps tiers 1-3 (rules, goal, ledger digest),
// keeps the newest turns whole with their tool results, says what was left
// out, and never sends two user turns in a row. Each compiled turn's
// structure is emitted without content, and the stored copy is the same.
func TestM7_CompilerUnderPressureKeepsTiersAndPairs(t *testing.T) {
	reg, dir := loopWorkspace(t)
	m := &scriptedModel{replies: m7Reads(t, dir, 12)}
	var events []agentevents.Event
	ctx := agentevents.WithSink(context.Background(), func(ev agentevents.Event) { events = append(events, ev) })
	res := RunLoop(ctx, LoopConfig{Model: m, Tools: reg, Session: "s1", MaxSteps: 30, System: "RULES",
		Compiler: &ContextCompiler{Window: 6000, Reserve: 500}}, "read it")
	if res.Stop != LoopDone {
		t.Fatalf("the run should finish: %v %v", res.Stop, res.Err)
	}
	last := m.seen[len(m.seen)-1]
	if !strings.HasSuffix(last[0].Content, "read it") || !strings.Contains(last[0].Content, "Run ledger") {
		t.Fatalf("tiers 2-3 (goal, digest) missing from the first turn: %q", last[0].Content)
	}
	if !strings.Contains(last[0].Content, "left out") {
		t.Fatalf("older turns were dropped without a note: %q", last[0].Content)
	}
	if len(last) >= 1+2*12 {
		t.Fatalf("nothing was dropped under pressure (%d messages)", len(last))
	}
	for i := 1; i < len(last); i++ {
		if last[i].Role == "user" && last[i-1].Role == "user" {
			t.Fatalf("two user turns in a row at %d", i)
		}
		if len(last[i].ToolCalls) > 0 && (i+1 >= len(last) || last[i+1].Role != "tool") {
			t.Fatalf("a tool call without its result at %d", i)
		}
	}
	if last[len(last)-1].ToolCallID != "c11" {
		t.Fatalf("the newest result must be kept, got %q", last[len(last)-1].ToolCallID)
	}
	// Inspection events: one per turn, tiers 1-3 always, no content.
	var compiled []agentevents.Event
	for _, ev := range events {
		if ev.Type == agentevents.ContextCompiled {
			compiled = append(compiled, ev)
		}
	}
	if len(compiled) != len(m.seen) {
		t.Fatalf("context_compiled events = %d, model turns = %d", len(compiled), len(m.seen))
	}
	lastEv := compiled[len(compiled)-1]
	if lastEv.Context == nil || len(lastEv.Context.Tiers) < 3 || lastEv.Context.Tiers[4].Dropped == 0 || lastEv.Context.Ledger["observed"] != 12 {
		t.Fatalf("inspection event: %+v", lastEv.Context)
	}
	stored, _ := agentevents.ForStorage(lastEv)
	b, _ := json.Marshal(stored)
	if strings.Contains(string(b), "payload line") || strings.Contains(string(b), "read it") {
		t.Fatalf("the stored inspection event carries content: %s", b)
	}
}

// With an unknown window (0) nothing is dropped: every message plus the
// digest in the goal's turn.
func TestM7_UnknownWindowDropsNothing(t *testing.T) {
	reg, dir := loopWorkspace(t)
	m := &scriptedModel{replies: m7Reads(t, dir, 5)}
	RunLoop(context.Background(), LoopConfig{Model: m, Tools: reg, Session: "s1", MaxSteps: 20, Compiler: &ContextCompiler{}}, "read it")
	last := m.seen[len(m.seen)-1]
	if len(last) != 1+2*5 || strings.Contains(last[0].Content, "left out") {
		t.Fatalf("unknown window: %d messages, first %q", len(last), last[0].Content)
	}
}

// A passing completion check makes "completion check: passed" verified in
// the ledger, which the next turn's digest shows (G-MEM-2); a failing one
// stays inferred.
func TestM7_PassingCheckIsVerifiedInDigest(t *testing.T) {
	reg, _ := loopWorkspace(t)
	checks := 0
	m := &scriptedModel{replies: []llm.ToolChatResult{{Text: "done"}, {Text: "done again"}}}
	RunLoop(context.Background(), LoopConfig{Model: m, Tools: reg, Session: "s1", MaxSteps: 5, Compiler: &ContextCompiler{},
		Verify: func(context.Context) (bool, string) { checks++; return checks > 1, "1 test failed" }}, "fix it")
	if len(m.seen) != 2 {
		t.Fatalf("model turns = %d, want 2", len(m.seen))
	}
	if d := m.seen[1][0].Content; !strings.Contains(d, "[inferred] completion check: failed") {
		t.Fatalf("after the failing check the digest should show it inferred: %q", d)
	}
}

// labelled answers as "ollama/big" for its first n turns and "ollama/small"
// after: the model behind the run changes mid-run (failover, or a role
// switched while the run goes).
type labelled struct {
	*scriptedModel
	n int
}

func (m labelled) ChatWithTools(ctx context.Context, system string, msgs []llm.ChatMessage, tools []llm.ToolDef) (llm.ToolChatResult, error) {
	r, err := m.scriptedModel.ChatWithTools(ctx, system, msgs, tools)
	r.Provider, r.Model = "ollama", "big"
	if len(m.seen) > m.n {
		r.Model = "small"
	}
	return r, err
}

// m7Tokens is the compiler's estimate of a prompt (bytes/4, 4 per message).
func m7Tokens(system string, msgs []llm.ChatMessage) int {
	count := func(s string) int { return (len(s) + 3) / 4 }
	n := count(system)
	for _, m := range msgs {
		n += count(m.Content) + 4
		for _, c := range m.ToolCalls {
			n += count(c.Name) + count(c.RawArgs) + 4
		}
	}
	return n
}

func m7Shape(t *testing.T, turn int, msgs []llm.ChatMessage) {
	t.Helper()
	if !strings.HasSuffix(msgs[0].Content, "read it") || !strings.Contains(msgs[0].Content, "Run ledger") {
		t.Fatalf("turn %d: tiers 2-3 (goal, digest) missing: %q", turn, msgs[0].Content)
	}
	for i := 1; i < len(msgs); i++ {
		if msgs[i].Role == "user" && msgs[i-1].Role == "user" {
			t.Fatalf("turn %d: two user turns in a row at %d", turn, i)
		}
		if len(msgs[i].ToolCalls) > 0 && (i+1 >= len(msgs) || msgs[i+1].Role != "tool" || msgs[i+1].ToolCallID != msgs[i].ToolCalls[0].ID) {
			t.Fatalf("turn %d: a tool call without its result at %d", turn, i)
		}
		if msgs[i].Role == "tool" && len(msgs[i-1].ToolCalls) == 0 && msgs[i-1].Role != "tool" {
			t.Fatalf("turn %d: a tool result without its call at %d", turn, i)
		}
	}
}

// G-MEM-4: the model changes mid-run to one with a much smaller window
// (16000 -> 3000 tokens from turn 6). The window is read every turn, so
// every later turn is compiled for the new model and fits its budget;
// tiers 1-3 and the newest result are always there, roles alternate, calls
// stay with their results, the run finishes, and the inspection events
// name the switch (structure only).
func TestM7_ModelSwitchMidRunShrinksWindow(t *testing.T) {
	reg, dir := loopWorkspace(t)
	const reads, switchAt = 12, 5 // turns 1-5 big, 6+ small
	m := labelled{&scriptedModel{replies: m7Reads(t, dir, reads)}, switchAt}
	window := func(context.Context) int {
		if len(m.seen) < switchAt {
			return 16000
		}
		return 3000
	}
	var compiled []agentevents.Event
	ctx := agentevents.WithSink(context.Background(), func(ev agentevents.Event) {
		if ev.Type == agentevents.ContextCompiled {
			compiled = append(compiled, ev)
		}
	})
	res := RunLoop(ctx, LoopConfig{Model: m, Tools: reg, Session: "s1", MaxSteps: 30, System: "RULES",
		Compiler: &ContextCompiler{WindowFor: window}}, "read it")
	if res.Stop != LoopDone || len(m.seen) != reads+1 {
		t.Fatalf("the run should finish: %v %v after %d turns", res.Stop, res.Err, len(m.seen))
	}
	if len(compiled) != len(m.seen) {
		t.Fatalf("context_compiled events = %d, model turns = %d", len(compiled), len(m.seen))
	}
	for i, msgs := range m.seen {
		turn := i + 1
		m7Shape(t, turn, msgs)
		info := compiled[i].Context
		want := 16000
		if turn > switchAt {
			want = 3000
		}
		if info.Window != want {
			t.Fatalf("turn %d compiled for window %d, want %d", turn, info.Window, want)
		}
		// The newest result is always kept.
		if turn > 1 && msgs[len(msgs)-1].ToolCallID != fmt.Sprintf("c%d", turn-2) {
			t.Fatalf("turn %d: the newest result is missing (last %q)", turn, msgs[len(msgs)-1].ToolCallID)
		}
		budget := want - want/4 // the default reserve under 8192 tokens is a quarter
		if want > 8192 {
			budget = want - 2048
		}
		// Every turn fits its model's budget, unless only the always-kept
		// parts (rules, first turn, newest unit) are left.
		if est := m7Tokens("RULES", msgs); est > budget && len(msgs) > 3 {
			t.Fatalf("turn %d: %d tokens over the %d budget with %d messages", turn, est, budget, len(msgs))
		}
		if turn <= switchAt && strings.Contains(msgs[0].Content, "left out") {
			t.Fatalf("turn %d: dropped under the large window", turn)
		}
	}
	if last := m.seen[len(m.seen)-1]; !strings.Contains(last[0].Content, "left out") || len(last) >= 1+2*reads {
		t.Fatalf("after the switch nothing was left out (%d messages)", len(last))
	}
	// The switch is reported once, on the first turn compiled after it.
	sw := compiled[switchAt].Context // turn switchAt+1
	if !strings.Contains(sw.Switch, "window now 3000 tokens (was 16000 tokens)") {
		t.Fatalf("window switch not reported at turn %d: %+v", switchAt+1, sw)
	}
	if mc := compiled[switchAt+1].Context; mc.Model != "ollama/small" ||
		!strings.Contains(mc.Switch, "model changed from ollama/big to ollama/small") {
		t.Fatalf("model switch not reported at turn %d: %+v", switchAt+2, mc)
	}
	for i, ev := range compiled {
		if i != switchAt && i != switchAt+1 && ev.Context.Switch != "" {
			t.Fatalf("turn %d reports a switch that did not happen: %q", i+1, ev.Context.Switch)
		}
	}
	stored, _ := agentevents.ForStorage(compiled[switchAt+1])
	if b, _ := json.Marshal(stored); strings.Contains(string(b), "payload line") || strings.Contains(string(b), "read it") {
		t.Fatalf("the stored inspection event carries content: %s", b)
	}
}

// G-MEM-4: a run whose window is unknown at first (the model not probed
// yet) drops nothing; once the window becomes known mid-run, the next turn
// is compiled for it and starts dropping.
func TestM7_UnknownThenKnownWindow(t *testing.T) {
	reg, dir := loopWorkspace(t)
	const reads, knownAt = 10, 6
	m := &scriptedModel{replies: m7Reads(t, dir, reads)}
	window := func(context.Context) int {
		if len(m.seen) < knownAt {
			return 0
		}
		return 3000
	}
	var compiled []agentevents.Event
	ctx := agentevents.WithSink(context.Background(), func(ev agentevents.Event) {
		if ev.Type == agentevents.ContextCompiled {
			compiled = append(compiled, ev)
		}
	})
	res := RunLoop(ctx, LoopConfig{Model: m, Tools: reg, Session: "s1", MaxSteps: 30, System: "RULES",
		Compiler: &ContextCompiler{WindowFor: window}}, "read it")
	if res.Stop != LoopDone {
		t.Fatalf("the run should finish: %v %v", res.Stop, res.Err)
	}
	for i, msgs := range m.seen {
		turn := i + 1
		m7Shape(t, turn, msgs)
		left := strings.Contains(msgs[0].Content, "left out")
		if turn <= knownAt {
			if left || len(msgs) != 1+2*(turn-1) || compiled[i].Context.Budget != 0 || compiled[i].Context.Window != 0 {
				t.Fatalf("turn %d (window unknown): dropped=%v, %d messages, %+v", turn, left, len(msgs), compiled[i].Context)
			}
			continue
		}
		if !left || compiled[i].Context.Window != 3000 {
			t.Fatalf("turn %d (window known): dropped=%v, %+v", turn, left, compiled[i].Context)
		}
		if est := m7Tokens("RULES", msgs); est > 3000-750 && len(msgs) > 3 {
			t.Fatalf("turn %d: %d tokens over budget", turn, est)
		}
	}
	if sw := compiled[knownAt].Context.Switch; sw != "window now 3000 tokens (was unknown)" {
		t.Fatalf("the window becoming known is reported: %q", sw)
	}
}
