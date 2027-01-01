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

	"github.com/sandeepbollavaram/vortex/internal/llm"
	"github.com/sandeepbollavaram/vortex/internal/models"
)

// fakeOllama answers /api/chat, /api/generate and /api/show; tools says
// whether /api/show lists the "tools" capability.
type fakeOllama struct {
	srv          *httptest.Server
	chats, shows atomic.Int32
	tools        bool
}

func newFakeOllama(t *testing.T, tools bool) *fakeOllama {
	f := &fakeOllama{tools: tools}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/show":
			f.shows.Add(1)
			caps := []string{"completion"}
			if f.tools {
				caps = append(caps, "tools", "vision")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"capabilities": caps, "model_info": map[string]any{"qwen2.context_length": 32768}})
		case "/api/chat":
			f.chats.Add(1)
			_, _ = w.Write([]byte(`{"message":{"role":"assistant","content":"from ollama"},"done":true,"done_reason":"stop"}`))
		case "/api/generate":
			f.chats.Add(1)
			_, _ = w.Write([]byte(`{"response":"from ollama","done":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// failingOpenAI answers every chat with 500.
func failingOpenAI(t *testing.T, hits *atomic.Int32) *httptest.Server {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		http.Error(w, "upstream down", http.StatusInternalServerError)
	}))
	t.Cleanup(s.Close)
	return s
}

func newPolicyGateway(t *testing.T, providers ...AIProvider) *AIGateway {
	t.Helper()
	g, err := NewAIGateway(AIGatewayConfig{Providers: providers})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

var userMsg = []ChatMessage{{Role: "user", Content: "hi"}}

// G-MOD-2: a role's models are tried in order; a failure gives way to the
// next compatible model; the registry measures both.
func TestModelPolicy_RoleOrderAndFallback(t *testing.T) {
	var openaiHits atomic.Int32
	oa := failingOpenAI(t, &openaiHits)
	ol := newFakeOllama(t, true)
	g := newPolicyGateway(t,
		AIProvider{Name: ProviderOllama, Endpoint: ol.srv.URL, Models: []string{"qwen"}, Priority: 1},
		AIProvider{Name: ProviderOpenAI, Endpoint: oa.URL, Models: []string{"gpt-x"}, Priority: 2, APIKey: "test"},
	)
	g.SetModelSettings(models.Settings{Roles: map[string][]string{models.RoleCode: {"openai/gpt-x", "ollama/qwen"}}})
	res, err := g.ChatWithTools(llm.WithRole(context.Background(), models.RoleCode), "", userMsg, nil)
	if err != nil || res.Provider != ProviderOllama || res.Model != "qwen" {
		t.Fatalf("%+v %v", res, err)
	}
	if openaiHits.Load() == 0 {
		t.Fatal("the role's first model wasn't tried first")
	}
	reg := map[string]models.Entry{}
	for _, e := range g.Registry() {
		reg[e.ID] = e
	}
	if f := reg["openai/gpt-x"].Failures; f.Evidence != models.Measured || f.Value != 1 || f.At.IsZero() {
		t.Fatalf("failures %+v", f)
	}
	if c := reg["ollama/qwen"].Calls; c.Evidence != models.Measured || c.Value != 1 {
		t.Fatalf("calls %+v", c)
	}
	if l := reg["ollama/qwen"].Latency; l.Evidence != models.Measured {
		t.Fatalf("latency %+v", l)
	}
	// Another role without a list uses the providers' order (ollama first).
	if res, err := g.ChatWithTools(context.Background(), "", userMsg, nil); err != nil || res.Provider != ProviderOllama {
		t.Fatalf("default role: %+v %v", res, err)
	}
}

// G-MOD-1 and G-MOD-2: probing asks the local server; a model it says
// can't call tools is never used for a tool-calling run, and the run stops
// with the reason.
func TestModelPolicy_ProbedCapabilitiesAndIncompatibleStops(t *testing.T) {
	ol := newFakeOllama(t, false)
	g := newPolicyGateway(t, AIProvider{Name: ProviderOllama, Endpoint: ol.srv.URL, Models: []string{"qwen"}})
	reg := g.Registry()
	if len(reg) != 1 || reg[0].Vision.Evidence != models.Unknown || reg[0].Context.Evidence != models.Unknown ||
		reg[0].Tools.Evidence != models.Declared || reg[0].Local.Evidence != models.Declared {
		t.Fatalf("before probing: %+v", reg)
	}
	if n, err := g.ProbeLocal(context.Background()); n != 1 || err != nil {
		t.Fatalf("probe: %d %v", n, err)
	}
	e := g.Registry()[0]
	if e.Tools.Evidence != models.Probed || e.Tools.Value != false || e.Context.Value != 32768 || e.Context.At.IsZero() || e.Vision.Value != false {
		t.Fatalf("after probing: %+v", e)
	}
	_, err := g.ChatWithTools(context.Background(), "", userMsg, nil)
	if !errors.Is(err, models.ErrNoCompatible) || !strings.Contains(err.Error(), "can't call tools") {
		t.Fatalf("an incompatible model: %v", err)
	}
	if ol.chats.Load() != 0 {
		t.Fatal("the incompatible model was called")
	}
}

// INV-9 / G-MOD-3: under strict offline only local models are candidates,
// and the network refuses anything else, even a call that slipped past.
func TestModelPolicy_StrictOffline(t *testing.T) {
	ol := newFakeOllama(t, true)
	g := newPolicyGateway(t,
		AIProvider{Name: ProviderClaude, Models: []string{"claude-sonnet-5-5"}, APIKey: "test", Priority: 1}, // cloud
		AIProvider{Name: ProviderOllama, Endpoint: ol.srv.URL, Models: []string{"qwen"}, Priority: 2},
	)
	g.SetModelSettings(models.Settings{Offline: true})
	res, err := g.ChatWithTools(context.Background(), "", userMsg, nil)
	if err != nil || res.Provider != ProviderOllama {
		t.Fatalf("offline chat: %+v %v", res, err)
	}
	if text, err := g.Complete(context.Background(), "hi", ""); err != nil || text != "from ollama" {
		t.Fatalf("offline completion: %q %v", text, err)
	}
	g.SetModelSettings(models.Settings{Offline: true, Roles: map[string][]string{models.RoleDefault: {"claude/claude-sonnet-5-5"}}})
	if _, err := g.ChatWithTools(context.Background(), "", userMsg, nil); !errors.Is(err, models.ErrNoCompatible) || !strings.Contains(err.Error(), "strict offline") {
		t.Fatalf("a cloud-only role under strict offline: %v", err)
	}
	for _, p := range g.EachProvider() {
		if p.Name() == ProviderClaude {
			if _, err := p.ChatWithTools(context.Background(), "", userMsg, nil); !errors.Is(err, models.ErrOffline) {
				t.Fatalf("a direct cloud call under strict offline: %v", err)
			}
		}
	}
	// The network level, on its own.
	for _, u := range []string{"https://api.anthropic.com/v1/messages", "http://93.184.216.34:9/"} {
		if _, err := g.client.Get(u); !errors.Is(err, models.ErrOffline) { //nolint:bodyclose // the test's connection or server is closed instead
			t.Fatalf("%s: %v", u, err)
		}
	}
	// Off again: nothing is filtered (the cloud model would be tried first).
	g.SetModelSettings(models.Settings{})
	if c, _ := g.toolCandidates(context.Background()); len(c) != 2 || c[0].Name != ProviderClaude {
		t.Fatalf("online candidates %v", c)
	}
}

// G-MEM-4: the window a tool-calling turn can count on is the smallest
// probed one among the models it may be routed to now: it follows a role
// switched mid-run, covers every failover candidate, and is 0 (unknown)
// when none of them was probed.
func TestToolContextWindow_FollowsCandidates(t *testing.T) {
	ol := newFakeOllama(t, true)
	g := newPolicyGateway(t, AIProvider{Name: ProviderOllama, Endpoint: ol.srv.URL, Models: []string{"big"}})
	if n := g.ToolContextWindow(context.Background()); n != 0 {
		t.Fatalf("nothing probed: %d, want 0", n)
	}
	g.models.mu.Lock()
	g.models.probes = map[string]models.Probe{"ollama/big": {Context: 16000}, "ollama/small": {Context: 3000}}
	g.models.mu.Unlock()
	if n := g.ToolContextWindow(context.Background()); n != 16000 {
		t.Fatalf("the provider's model: %d, want 16000", n)
	}
	g.SetModelSettings(models.Settings{Roles: map[string][]string{
		models.RoleDefault: {"ollama/big"}, models.RoleCode: {"ollama/big", "ollama/small"}}})
	if n := g.ToolContextWindow(context.Background()); n != 16000 {
		t.Fatalf("default role: %d, want 16000", n)
	}
	if n := g.ToolContextWindow(llm.WithRole(context.Background(), models.RoleCode)); n != 3000 {
		t.Fatalf("a role that may fail over to the small model: %d, want 3000", n)
	}
	g.SetModelSettings(models.Settings{Roles: map[string][]string{models.RoleDefault: {"ollama/small"}}})
	if n := g.ToolContextWindow(context.Background()); n != 3000 {
		t.Fatalf("after the role was switched: %d, want 3000", n)
	}
	g.SetModelSettings(models.Settings{Roles: map[string][]string{models.RoleDefault: {"ollama/unprobed"}}})
	if n := g.ToolContextWindow(context.Background()); n != 0 {
		t.Fatalf("an unprobed model: %d, want 0", n)
	}
}
