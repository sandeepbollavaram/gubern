package ledger

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// G-MEM-3 (property): whatever the pressure, the compiled prompt keeps the
// goal and the ledger digest, never separates a tool call from its
// results, keeps the newest turns, and says when older ones were left out.
func TestCompile_TiersSurviveAnyPressure(t *testing.T) {
	r := rand.New(rand.NewSource(11))
	for run := 0; run < 400; run++ {
		msgs := []llm.ChatMessage{{Role: "user", Content: "GOAL: fix the build"}}
		for i := 0; i < r.Intn(40); i++ {
			if r.Intn(2) == 0 {
				msgs = append(msgs, llm.ChatMessage{Role: "assistant", Content: fmt.Sprintf("turn %d", i),
					ToolCalls: []llm.ToolCall{{ID: fmt.Sprintf("c%d", i), Name: "read_file", RawArgs: `{"path":"x"}`}}})
				msgs = append(msgs, llm.ChatMessage{Role: "tool", ToolCallID: fmt.Sprintf("c%d", i), Content: strings.Repeat("o", r.Intn(4000))})
			} else {
				msgs = append(msgs, llm.ChatMessage{Role: "assistant", Content: strings.Repeat("a", r.Intn(800))})
			}
		}
		window := 200 + r.Intn(6000)
		c := Compile(CompileInput{System: "RULES", Messages: msgs, Digest: "Run ledger:\n- [verified] build: ok", Window: window, Reserve: 100})
		// Tiers 2 and 3 share the first turn (no two user turns in a row).
		if !strings.HasPrefix(c.Messages[0].Content, "Run ledger:\n- [verified] build: ok") ||
			!strings.HasSuffix(c.Messages[0].Content, "GOAL: fix the build") {
			t.Fatalf("run %d: tiers 2-3 missing: %+v", run, c.Messages[:1])
		}
		for i := 1; i < len(c.Messages); i++ {
			if c.Messages[i].Role == "user" && c.Messages[i-1].Role == "user" {
				t.Fatalf("run %d: two user turns in a row at %d", run, i)
			}
		}
		if c.Tiers[0].Name != "rules" || c.Tiers[1].Name != "goal" || c.Tiers[2].Name != "ledger digest" {
			t.Fatal(c.Tiers)
		}
		// Every tool result follows its call; every call has its results.
		for i, m := range c.Messages {
			if m.Role == "tool" {
				ok := false
				for k := i - 1; k >= 0 && (c.Messages[k].Role == "tool" || len(c.Messages[k].ToolCalls) > 0); k-- {
					for _, tc := range c.Messages[k].ToolCalls {
						if tc.ID == m.ToolCallID {
							ok = true
						}
					}
				}
				if !ok {
					t.Fatalf("run %d: a tool result without its call", run)
				}
			}
			if len(m.ToolCalls) > 0 && (i+1 >= len(c.Messages) || c.Messages[i+1].Role != "tool") {
				t.Fatalf("run %d: a tool call without its result", run)
			}
		}
		if len(msgs) > 1 && c.Tiers[4].Dropped == 0 && len(c.Messages) != len(msgs) {
			t.Fatalf("run %d: nothing dropped but messages missing", run)
		}
		if c.Tiers[4].Dropped > 0 && !strings.Contains(c.Messages[0].Content, "left out") {
			t.Fatalf("run %d: dropped turns without a note", run)
		}
		// The newest message, if anything after the goal is kept, is the run's newest.
		// The newest unit is always kept, whatever the pressure (a model
		// needs its latest result to take the next step).
		if len(msgs) > 1 && c.Messages[len(c.Messages)-1].Content != msgs[len(msgs)-1].Content {
			t.Fatalf("run %d: the newest turn was dropped", run)
		}
	}
}

func TestCompile_NoPressureKeepsAll(t *testing.T) {
	msgs := []llm.ChatMessage{{Role: "user", Content: "goal"}, {Role: "assistant", Content: "a"}, {Role: "user", Content: "b"}}
	c := Compile(CompileInput{System: "s", Messages: msgs, Window: 0})
	if len(c.Messages) != 3 || c.Tiers[4].Dropped != 0 {
		t.Fatalf("%+v", c)
	}
}
