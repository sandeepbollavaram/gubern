package ledger

import (
	"fmt"
	"strings"

	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// The context compiler (E4 stage 1, G-MEM-3): each turn's prompt is built
// from tiers, and under pressure the lower tiers give way first:
//
//	1 rules (the system prompt) — always
//	2 the goal (the run's first user message) — always
//	3 the ledger digest — always
//	4 recent turns — kept whole, newest first, while they fit
//	5 older turns — dropped first; a note says how many were left out
//
// A tool call is never separated from its results (a model must see both
// or neither). Tokens are estimated at 4 bytes each unless a counter is
// given.

// Tier describes one tier in a compiled prompt (for inspection, G-MEM-8).
type Tier struct {
	N        int    `json:"tier"`
	Name     string `json:"name"`
	Messages int    `json:"messages"`
	Tokens   int    `json:"tokens"`
	Dropped  int    `json:"dropped,omitempty"`
	Why      string `json:"why"`
}

// CompileInput is what a turn's prompt is made from.
type CompileInput struct {
	System string
	// Messages is the run so far; Messages[0] is the goal.
	Messages []llm.ChatMessage
	Digest   string
	// Window is the model's context window in tokens; Reserve is kept free
	// for the answer.
	Window, Reserve int
	// Count estimates tokens (nil: bytes/4).
	Count func(string) int
}

// Compiled is a turn's prompt and how it was made.
type Compiled struct {
	Messages []llm.ChatMessage `json:"-"`
	Tiers    []Tier            `json:"tiers"`
	Tokens   int               `json:"tokens"`
	Budget   int               `json:"budget"`
	// Pressure is the share of the budget used, 0–1 (over 1: the always
	// tiers alone exceed it; they are still sent).
	Pressure float64 `json:"pressure"`
}

// Compile builds a turn's prompt within the window.
func Compile(in CompileInput) Compiled {
	count := in.Count
	if count == nil {
		count = func(s string) int { return (len(s) + 3) / 4 }
	}
	msgTokens := func(m llm.ChatMessage) int {
		n := count(m.Content) + 4
		for _, c := range m.ToolCalls {
			n += count(c.Name) + count(c.RawArgs) + 4
		}
		return n
	}
	budget := in.Window - in.Reserve
	if in.Window <= 0 {
		budget = 1 << 30
	}
	out := Compiled{Budget: budget}
	used := count(in.System)
	out.Tiers = append(out.Tiers, Tier{N: 1, Name: "rules", Messages: 1, Tokens: used, Why: "always included"})
	if len(in.Messages) == 0 {
		out.Tokens = used
		return out
	}
	goal := in.Messages[0]
	gt := msgTokens(goal)
	used += gt
	out.Tiers = append(out.Tiers, Tier{N: 2, Name: "goal", Messages: 1, Tokens: gt, Why: "always included"})
	digest := llm.ChatMessage{Role: "user", Content: in.Digest}
	dt := 0
	if in.Digest != "" {
		dt = msgTokens(digest)
		used += dt
	}
	out.Tiers = append(out.Tiers, Tier{N: 3, Name: "ledger digest", Messages: boolInt(in.Digest != ""), Tokens: dt, Why: "always included"})

	// Group the rest into units that can't be split: an assistant turn with
	// tool calls and the tool results that answer it.
	rest := in.Messages[1:]
	var units [][]llm.ChatMessage
	for i := 0; i < len(rest); {
		j := i + 1
		if len(rest[i].ToolCalls) > 0 {
			for j < len(rest) && rest[j].Role == "tool" {
				j++
			}
		}
		units = append(units, rest[i:j])
		i = j
	}
	// Newest first while they fit; the rest is dropped (oldest first). The
	// newest unit is always kept, like tiers 1-3: without the latest tool
	// result a model can't take its next step (found on the real binary,
	// a 3 KB result against a 3000-token window).
	keepFrom := len(units)
	recentTokens, recentMsgs := 0, 0
	for k := len(units) - 1; k >= 0; k-- {
		ut := 0
		for _, m := range units[k] {
			ut += msgTokens(m)
		}
		if used+ut > budget && k < len(units)-1 {
			break
		}
		used += ut
		recentTokens += ut
		recentMsgs += len(units[k])
		keepFrom = k
	}
	dropped := 0
	for _, u := range units[:keepFrom] {
		dropped += len(u)
	}
	// The digest and the "left out" note go into the goal's turn, before
	// the goal, so the request is what the model reads last: a prompt never
	// has two user turns in a row (providers that require alternating roles
	// refuse it).
	var lead []string
	if in.Digest != "" {
		lead = append(lead, strings.TrimRight(digest.Content, "\n"))
	}
	if dropped > 0 {
		note := fmt.Sprintf("(%d earlier messages were left out to fit the context window; the run ledger keeps what was established.)", dropped)
		lead = append(lead, note)
		used += count(note)
	}
	first := goal
	if len(lead) > 0 {
		first.Content = strings.Join(lead, "\n\n") + "\n\n" + goal.Content
	}
	msgs := []llm.ChatMessage{first}
	for _, u := range units[keepFrom:] {
		msgs = append(msgs, u...)
	}
	out.Messages = msgs
	out.Tiers = append(out.Tiers,
		Tier{N: 4, Name: "recent turns", Messages: recentMsgs, Tokens: recentTokens, Why: "newest first, while they fit"},
		Tier{N: 5, Name: "older turns", Dropped: dropped, Why: map[bool]string{true: "left out under pressure, oldest first", false: "none left out"}[dropped > 0]})
	out.Tokens = used
	if budget > 0 {
		out.Pressure = float64(used) / float64(budget)
	}
	return out
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
