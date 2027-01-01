package messaging

// Scoped re-review of the final-gate fixes (2026-12-14), FG-5: which model
// calls end with a cancelled caller. The real AIGateway (an
// OpenAI-compatible provider on 127.0.0.1, so the 5-minute local floor
// applies) under the real coordinator; the provider holds each answer for 4
// seconds and the caller is cancelled after 300 ms. A test that shows a real
// problem fails with "FINDING:".

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/agents"
	"github.com/sandeepbollavaram/vortex/internal/authz"
)

const fgrHold = 4 * time.Second

func fgrSlowGateway(t *testing.T) (*AIGateway, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-time.After(fgrHold):
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"GENERAL"}}],"usage":{"total_tokens":3}}`)
	}))
	t.Cleanup(srv.Close)
	g, err := NewAIGateway(AIGatewayConfig{Providers: []AIProvider{{Name: ProviderOpenAI, APIKey: "k", Endpoint: srv.URL, Models: []string{"m"}}}})
	if err != nil {
		t.Fatal(err)
	}
	return g, &hits
}

func fgrCoordinator(t *testing.T, g *AIGateway) *agents.Coordinator {
	t.Helper()
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "notes.txt"), []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	reg := agents.NewToolRegistry()
	if err := agents.RegisterLocalTools(reg, agents.LocalFSConfig{Root: ws}); err != nil {
		t.Fatal(err)
	}
	c, err := agents.NewCoordinator(agents.CoordinatorConfig{Bus: agents.NewBus(), AIGateway: g, LocalTools: reg, WorkingDir: ws,
		Approval: func(context.Context, agents.ApprovalRequest) bool { return false }})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// How long HandleMessageStream takes to return after the caller cancels at
// 300 ms, for a message and mode.
func fgrAfterCancel(t *testing.T, msg, mode string) (time.Duration, int32) {
	t.Helper()
	g, hits := fgrSlowGateway(t)
	c := fgrCoordinator(t, g)
	ctx, cancel := context.WithCancel(authz.WithPrincipal(context.Background(), "owner"))
	defer cancel()
	ctx = agentevents.WithMode(ctx, mode)
	time.AfterFunc(300*time.Millisecond, cancel)
	start := time.Now()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = c.HandleMessageStream(ctx, msg, "web:fgr", func(string) {})
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the coordinator did not return in 30 s")
	}
	return time.Since(start), hits.Load()
}

// An agent run is the case the fix names: it must end with its caller. The
// default chat level (assist, L1) runs the same loop read-only.
func TestFGR_AgentRunEndsWithCancelledCaller(t *testing.T) {
	for _, mode := range []string{"operate", "assist"} {
		took, hits := fgrAfterCancel(t, "/agent summarise my notes", mode)
		t.Logf("agent run, mode %s: returned %v after a cancel at 300 ms (%d provider hits)", mode, took.Round(time.Millisecond), hits)
		if took > fgrHold-time.Second {
			t.Errorf("FINDING: a cancelled agent run (%s) kept its model call for %v", mode, took.Round(time.Millisecond))
		}
	}
}

// Answer-only routes (Ask mode, L0, a general question in assist) are
// detached from the caller on purpose by the coordinator (handleMessageInner
// runs them on a fresh 120 s context for the TUI). They run no tools, so a
// cancelled caller leaves no effect behind, only a goroutine and a held
// connection; recorded, not failed.
func TestFGR_AnswerOnlyRoutesAfterCancel(t *testing.T) {
	for _, c := range []struct{ name, msg, mode string }{
		{"/agent in ask mode", "/agent summarise my notes", "ask"},
		{"general question, ask", "What is a goroutine and how does the scheduler use it?", "ask"},
		{"general question, assist", "What is a goroutine and how does the scheduler use it?", "assist"},
		{"general question, operate", "What is a goroutine and how does the scheduler use it?", "operate"},
	} {
		took, hits := fgrAfterCancel(t, c.msg, c.mode)
		t.Logf("observed: %s: returned %v after a cancel at 300 ms (%d provider hits; the provider holds %v)", c.name, took.Round(time.Millisecond), hits, fgrHold)
	}
}

// `gubern ai probe` (cmd/ai.go) runs agents.ProbeModel over each provider
// with a 3-minute limit and the command's own context (Ctrl-C). It is an
// evaluation of a model, like EvaluateTools, but its context is not marked.
func TestFGR_ProbeModelHonoursItsDeadline(t *testing.T) {
	g, hits := fgrSlowGateway(t)
	providers := g.EachProvider()
	if len(providers) == 0 {
		t.Fatal("no provider")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	checks := agents.ProbeModel(ctx, providers[0])
	took := time.Since(start)
	t.Logf("ProbeModel with a 300 ms limit returned %d checks after %v (%d provider hits; the provider holds %v per call)", len(checks), took.Round(time.Millisecond), hits.Load(), fgrHold)
	if took > fgrHold-time.Second {
		t.Errorf("FINDING: `gubern ai probe` evaluates a model with a context limit (3 minutes, and Ctrl-C), but its calls are not marked with llm.WithCallFollowsCaller, so a local model call ignores the limit and keeps the command waiting %v (up to 5 minutes per call); cmd/ai.go runAIProbe -> agents.ProbeModel -> doJSON", took.Round(time.Millisecond))
	}
}
