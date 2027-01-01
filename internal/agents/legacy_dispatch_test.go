package agents

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// R3 G-5, agents.legacy_dispatch: on (the temporary compatibility setting)
// keeps the keyword routes; off (the default) runs the same message as an
// agent-loop run. Local slash commands stay direct either way.
func TestLegacyDispatch_OnKeepsKeywordRoutes(t *testing.T) {
	model := &scriptedModel{replies: []llm.ToolChatResult{{Text: "the loop answered"}}}
	c, _ := agentCoord(t, toolGateway{model}, nil)
	c.SetLegacyDispatch(true)
	var gotQuery string
	c.cfg.Research = func(_ context.Context, q string, _ func(string)) (string, error) {
		gotQuery = q
		return "research handler: " + q, nil
	}
	out, err := c.HandleMessage(context.Background(), "research go web frameworks", "ld1")
	if err != nil {
		t.Fatal(err)
	}
	if gotQuery != "go web frameworks" || !strings.Contains(out, "research handler") {
		t.Fatalf("legacy on: %q (query %q)", out, gotQuery)
	}
}

func TestLegacyDispatch_OffRunsOnTheLoop(t *testing.T) {
	model := &scriptedModel{replies: []llm.ToolChatResult{{Text: "the loop answered"}}}
	c, dir := agentCoord(t, toolGateway{model}, nil)
	if c.Legacy() {
		t.Fatal("a new coordinator must default to the one engine (G-5)")
	}
	research := false
	c.cfg.Research = func(context.Context, string, func(string)) (string, error) {
		research = true
		return "", nil
	}
	out, err := c.HandleMessage(context.Background(), "research go web frameworks", "ld2")
	if err != nil {
		t.Fatal(err)
	}
	if research || !strings.Contains(out, "the loop answered") {
		t.Fatalf("legacy off: %q (research handler called: %v)", out, research)
	}

	// A local slash command stays direct: no model turn.
	if err := os.WriteFile(filepath.Join(dir, "x.txt"), []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := len(model.seen)
	out, err = c.HandleMessage(context.Background(), "/read x.txt", "ld3")
	if err != nil {
		t.Fatal(err)
	}
	if len(model.seen) != before || !strings.Contains(out, "File read") {
		t.Fatalf("/read went through the model (calls %d→%d) or lost its output: %q", before, len(model.seen), out)
	}
}
