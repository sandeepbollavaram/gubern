package messaging

// Final security gate (2026-12-14): the local model gateway's 5-minute call
// floor. A test showing a real problem fails with "FINDING:".

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/llm"
	"github.com/sandeepbollavaram/vortex/internal/models"
)

// FG-GW-1: doJSON moves every call onto a fresh background context with a
// floor (now 5 minutes for a local endpoint), so neither the caller's
// cancellation (a stopped run, a closed request) nor evalCaseWait (60 s per
// evaluation case) ends the HTTP call. Shown with a hold of 3 s against a
// caller deadline of 300 ms.
func TestFG_LocalCallIgnoresCallerDeadline(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(3 * time.Second):
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"message":{"content":"hello"},"done_reason":"stop"}`))
	}))
	defer srv.Close()
	defer close(release)

	g, err := NewAIGateway(AIGatewayConfig{Providers: []AIProvider{{Name: ProviderOllama, Endpoint: srv.URL, Models: []string{"m"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, floor := g.clientFor(srv.URL + "/api/chat"); floor != localCallTimeout {
		t.Fatalf("expected the local floor for %s, got %v", srv.URL, floor)
	}
	// Fixed 2026-12-14 (FG-5): the callers the finding names (agent runs,
	// evaluation cases) mark their context with llm.WithCallFollowsCaller,
	// as RunLoop and EvaluateTools now do, so the call ends with them.
	// Unmarked callers keep the deliberate detach (TestLocalCallUnmarked...).
	ctx, cancel := context.WithTimeout(llm.WithCallFollowsCaller(context.Background()), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, _ = g.toolsOllama(ctx, g.cfg.Providers[0], "m", "s", []ChatMessage{{Role: "user", Content: "hi"}}, nil)
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("FINDING: a local model call outlived its caller's 300 ms deadline by %v (ai_gateway.go doJSON detaches onto a %v floor); a cancelled or stopped run, or an evaluation case bounded by evalCaseWait, keeps the call and its goroutine for up to 5 minutes", took.Round(time.Millisecond), localCallTimeout)
	}
}

// The 5-minute floor applies only to a host that is literally local: names
// other than "localhost" (even ones that resolve to loopback), and URLs that
// only mention a local address, get the ordinary floor.
func TestFG_LocalFloorOnlyForLiteralLocalHosts(t *testing.T) {
	g, err := NewAIGateway(AIGatewayConfig{Providers: []AIProvider{{Name: ProviderOllama}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{
		"http://127.0.0.1.nip.io:11434/api/chat",
		"http://localhost.:11434/api/chat",
		"http://127.0.0.1@example.com/api/chat",
		"http://example.com/127.0.0.1:11434",
		"http://example.com/?h=localhost",
		"http://[::ffff:8.8.8.8]/api/chat",
		"http://8.8.8.8/api/chat",
		"http://0x7f000001/api/chat",
		"https://api.openai.com/v1/chat/completions",
	} {
		if _, floor := g.clientFor(u); floor != minAICallTimeout {
			t.Errorf("%s got the local floor %v", u, floor)
		}
	}
	for _, u := range []string{"http://localhost:11434/api/chat", "http://127.0.0.1:11434/x", "http://[::1]:11434/x", "http://10.1.2.3:11434/x"} {
		if _, floor := g.clientFor(u); floor != localCallTimeout {
			t.Errorf("%s did not get the local floor", u)
		}
	}
	if models.LocalEndpoint("evil.example:11434") {
		t.Error("a DNS name was treated as local")
	}
}
