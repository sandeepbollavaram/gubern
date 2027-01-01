package messaging

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/models"
)

// evalModel is a fake local model server. skill "good" answers every case
// right; "chatty" calls the tool even when none is needed; "talker" never
// makes a tool call.
type evalModel struct {
	srv   *httptest.Server
	chats atomic.Int32
}

func newEvalModel(t *testing.T, skill string) *evalModel {
	f := &evalModel{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if r.URL.Path != "/api/chat" || len(body.Messages) == 0 {
			http.NotFound(w, r)
			return
		}
		f.chats.Add(1)
		last := body.Messages[len(body.Messages)-1]
		text := func(s string) {
			_ = json.NewEncoder(w).Encode(map[string]any{"message": map[string]any{"role": "assistant", "content": s}, "done": true, "done_reason": "stop"})
		}
		call := func(name string, args map[string]any) {
			_ = json.NewEncoder(w).Encode(map[string]any{"message": map[string]any{"role": "assistant", "content": "",
				"tool_calls": []any{map[string]any{"function": map[string]any{"name": name, "arguments": args}}}}, "done": true, "done_reason": "stop"})
		}
		switch {
		case skill == "talker":
			text("I would use a tool for that, hello 13.")
		case last.Role == "tool":
			text("It is -13 degrees in Oslo.")
		case strings.Contains(last.Content, "Paris"):
			call("get_weather", map[string]any{"city": "Paris"})
		case strings.Contains(last.Content, "folder named src"):
			call("list_directory", map[string]any{"path": "src"})
		case strings.Contains(last.Content, "Add 17 and 25"):
			call("add_numbers", map[string]any{"a": 17, "b": 25})
		case skill == "chatty":
			call("get_weather", map[string]any{"city": "hello"})
		default:
			text("hello")
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// V1, V4, V5: the five cases give a measured result; only an all-pass model
// is agent-capable; a model that can't make tool calls is no longer used for
// tool runs, one that merely over-calls still is.
func TestEvaluateTools(t *testing.T) {
	for skill, want := range map[string]struct {
		passed        int
		capable, used bool
	}{
		"good":   {5, true, true},
		"chatty": {4, false, true},
		"talker": {2, false, false}, // "hello" and the number, no calls
	} {
		m := newEvalModel(t, skill)
		g := newPolicyGateway(t, AIProvider{Name: ProviderOllama, Endpoint: m.srv.URL, Models: []string{"m"}, Priority: 1})
		before := g.Registry()[0]
		if before.AgentCapable.Known() || before.Evaluation != nil {
			t.Fatalf("%s: capable before any evaluation: %+v", skill, before.AgentCapable)
		}
		ev, err := g.EvaluateTools(context.Background(), "ollama/m")
		if err != nil {
			t.Fatalf("%s: %v", skill, err)
		}
		if ev.Total != 5 || ev.Passed != want.passed || m.chats.Load() != 5 {
			t.Errorf("%s: %d/%d with %d calls to the model: %+v", skill, ev.Passed, ev.Total, m.chats.Load(), ev.Cases)
		}
		e := g.Registry()[0]
		capable, known := e.AgentCapable.Bool()
		if !known || capable != want.capable || e.AgentCapable.Evidence != models.Measured || e.AgentCapable.At.IsZero() {
			t.Errorf("%s: agent_capable = %+v", skill, e.AgentCapable)
		}
		cands, reasons := g.toolCandidates(context.Background())
		if used := len(cands) == 1; used != want.used {
			t.Errorf("%s: used for tools = %v (%v)", skill, used, reasons)
		}
		if !want.used {
			_, err := g.ChatWithTools(context.Background(), "s", userMsg, nil)
			if !errors.Is(err, models.ErrNoCompatible) || !strings.Contains(err.Error(), "failed the tool-calling evaluation") {
				t.Errorf("%s: a run on a failed model: %v", skill, err)
			}
		}
	}
}

// V2, V3: cloud models are refused before anything is sent; unknown models
// and a dead server give no result; one evaluation at a time.
func TestEvaluateTools_Refusals(t *testing.T) {
	var hits atomic.Int32
	cloud := failingOpenAI(t, &hits)
	m := newEvalModel(t, "good")
	g := newPolicyGateway(t,
		AIProvider{Name: ProviderOllama, Endpoint: m.srv.URL, Models: []string{"m"}, Priority: 1},
		AIProvider{Name: ProviderOpenAI, Endpoint: "https://api.openai.com/v1", Models: []string{"gpt-x"}, Priority: 2, APIKey: "test"},
	)
	for id, want := range map[string]error{
		"openai/gpt-x": models.ErrNotLocal,
		"ollama/other": models.ErrUnknownModel,
		"nope/m":       models.ErrUnknownModel,
		"noslash":      models.ErrBadModelID,
	} {
		if _, err := g.EvaluateTools(context.Background(), id); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", id, err, want)
		}
	}
	if m.chats.Load() != 0 || hits.Load() != 0 {
		t.Fatal("something was sent for a refused evaluation")
	}
	g.models.evaluating.Lock()
	if _, err := g.EvaluateTools(context.Background(), "ollama/m"); !errors.Is(err, models.ErrEvaluating) {
		t.Errorf("a second evaluation: %v", err)
	}
	g.models.evaluating.Unlock()

	down := newPolicyGateway(t, AIProvider{Name: ProviderOllama, Endpoint: cloud.URL, Models: []string{"m"}, Priority: 1})
	if _, err := down.EvaluateTools(context.Background(), "ollama/m"); err == nil {
		t.Fatal("a failing server produced a result")
	}
	if e := down.Registry()[0]; e.AgentCapable.Known() {
		t.Fatalf("a server failure was recorded against the model: %+v", e.AgentCapable)
	}
}
