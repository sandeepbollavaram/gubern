package messaging

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestProviderBreaker_OpensCoolsDownAndCloses(t *testing.T) {
	now := time.Unix(1000, 0)
	b := newProviderBreakers(func() time.Time { return now })
	p := AIProvider{Name: ProviderClaude}
	ctx := context.Background()
	down := errors.New("dial tcp: connection refused")

	for i := 0; i < providerBreakerThreshold; i++ {
		if err := b.allow(p); err != nil {
			t.Fatalf("call %d refused before the breaker opened: %v", i, err)
		}
		b.done(ctx, p, down)
	}
	st := b.status()
	if len(st) != 1 || st[0].Breaker != BreakerOpen || st[0].Failures != providerBreakerThreshold {
		t.Fatalf("after %d failures: %+v", providerBreakerThreshold, st)
	}
	err := b.allow(p)
	if !errors.Is(err, ErrProviderPaused) {
		t.Fatalf("open breaker let a call through: %v", err)
	}

	now = now.Add(providerBreakerCooldown + time.Second)
	if b.status()[0].Breaker != BreakerHalfOpen {
		t.Errorf("after the cooldown: %+v", b.status())
	}
	if err := b.allow(p); err != nil {
		t.Fatalf("no trial call: %v", err)
	}
	if err := b.allow(p); err == nil {
		t.Error("a second call went out during the trial")
	}
	b.done(ctx, p, down) // the trial fails: open again at once
	if b.status()[0].Breaker != BreakerOpen {
		t.Errorf("failed trial didn't reopen: %+v", b.status())
	}

	now = now.Add(providerBreakerCooldown + time.Second)
	_ = b.allow(p)
	b.done(ctx, p, nil) // the trial succeeds: closed
	if st := b.status()[0]; st.Breaker != BreakerClosed || st.Failures != 0 || st.LastError != "" {
		t.Errorf("successful trial didn't close: %+v", st)
	}
}

func TestProviderBreaker_OnlyOutagesCount(t *testing.T) {
	b := newProviderBreakers(nil)
	p := AIProvider{Name: ProviderOpenAI}
	bg := context.Background()
	cancelled, cancel := context.WithCancel(bg)
	cancel()

	cases := []struct {
		ctx context.Context
		err error
	}{
		{bg, errors.New(`openai: status 400: {"error":"bad request"}`)},
		{bg, errors.New(`openai: status 401: invalid key`)},
		{bg, errors.New(`openai: status 404: no such model`)},
		{cancelled, context.Canceled},
		{bg, ErrProviderPaused},
	}
	for i := 0; i < 3; i++ {
		for _, c := range cases {
			_ = b.allow(p)
			b.done(c.ctx, p, c.err)
		}
	}
	if st := b.status()[0]; st.Breaker != BreakerClosed || st.Failures != 0 {
		t.Fatalf("non-outage errors moved the breaker: %+v", st)
	}

	for _, e := range []string{"status 500: x", "status 503: x", "status 429: slow down", "read: connection reset", "context deadline exceeded"} {
		if !countsAsOutage(bg, errors.New(e)) {
			t.Errorf("%q should count as an outage", e)
		}
	}
}

func TestProviderBreaker_KeyedByProviderAndHost(t *testing.T) {
	b := newProviderBreakers(nil)
	ctx := context.Background()
	a := AIProvider{Name: ProviderOllama, Endpoint: "http://gpu-a:11434"}
	c := AIProvider{Name: ProviderOllama, Endpoint: "http://gpu-b:11434/"}
	for i := 0; i < providerBreakerThreshold; i++ {
		_ = b.allow(a)
		b.done(ctx, a, errors.New("connection refused"))
	}
	if err := b.allow(c); err != nil {
		t.Fatalf("a different endpoint of the same provider was paused: %v", err)
	}
	st := b.status()
	if len(st) != 2 || st[0].Host != "gpu-a:11434" || st[0].Breaker != BreakerOpen || st[1].Breaker != BreakerClosed {
		t.Errorf("status: %+v", st)
	}
}

// End to end: a primary provider that keeps failing is skipped without a
// request once its breaker opens, on the plain, streaming and tool-calling
// paths alike, and the fallback keeps answering.
func TestAIGateway_BreakerSkipsAFailingProvider(t *testing.T) {
	var hits atomic.Int32
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		http.Error(w, "upstream overloaded", http.StatusServiceUnavailable)
	}))
	defer failing.Close()
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"fallback"}}],"usage":{"total_tokens":5}}`)
	}))
	defer ok.Close()

	g, err := NewAIGateway(AIGatewayConfig{
		Providers: []AIProvider{
			{Name: ProviderClaude, APIKey: "sk-secret-do-not-show", Endpoint: failing.URL, Models: []string{"c"}, Priority: 0},
			{Name: ProviderOpenAI, APIKey: "k", Endpoint: ok.URL, Models: []string{"gpt"}, Priority: 1},
		},
		Client: ok.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for i := 0; i < providerBreakerThreshold; i++ {
		if out, err := g.Complete(ctx, "hi", "sys"); err != nil || out != "fallback" {
			t.Fatalf("call %d: %q, %v", i, out, err)
		}
	}
	if n := hits.Load(); n != providerBreakerThreshold {
		t.Fatalf("failing provider got %d requests, want %d", n, providerBreakerThreshold)
	}

	// Breaker open: more calls on every path, none reach the failing provider.
	if out, err := g.Complete(ctx, "hi", "sys"); err != nil || out != "fallback" {
		t.Fatalf("Complete with the breaker open: %q, %v", out, err)
	}
	if _, err := g.CompleteStream(ctx, "hi", "sys", func(string) {}); err != nil {
		t.Logf("CompleteStream: %v (the fallback's stream shape is not under test)", err)
	}
	_, _ = g.ChatWithTools(ctx, "sys", []ChatMessage{{Role: "user", Content: "hi"}}, nil)
	if n := hits.Load(); n != providerBreakerThreshold {
		t.Errorf("open breaker still let %d requests through", n-providerBreakerThreshold)
	}

	var claude *ProviderHealth
	for _, h := range g.ProviderHealth() {
		if h.Name == ProviderClaude {
			h := h
			claude = &h
		}
	}
	if claude == nil || claude.Breaker != BreakerOpen || claude.Failures != providerBreakerThreshold {
		t.Fatalf("provider health: %+v", g.ProviderHealth())
	}
	if !strings.Contains(claude.LastError, "503") || claude.OpenUntil.IsZero() {
		t.Errorf("health lacks the cause: %+v", claude)
	}
	if strings.Contains(claude.Host, "http") || strings.Contains(claude.LastError+claude.Host, "sk-secret") {
		t.Errorf("health leaks more than the host: %+v", claude)
	}
}

// Asked for one model only (no fallback), a paused provider fails at once
// with an error that says so.
func TestAIGateway_BreakerFailsFastForOneModel(t *testing.T) {
	var hits atomic.Int32
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		http.Error(w, "bad gateway", http.StatusBadGateway)
	}))
	defer slow.Close()
	g, _ := NewAIGateway(AIGatewayConfig{
		Providers: []AIProvider{{Name: ProviderOpenAI, APIKey: "k", Endpoint: slow.URL, Models: []string{"gpt"}}},
		Client:    slow.Client(),
	})
	ctx := context.Background()
	for i := 0; i < providerBreakerThreshold; i++ {
		_, _, _ = g.CompleteForModel(ctx, "gpt", "hi", "")
	}
	_, _, err := g.CompleteForModel(ctx, "gpt", "hi", "")
	if !errors.Is(err, ErrProviderPaused) || !strings.Contains(err.Error(), "trying again in") {
		t.Fatalf("want a paused error, got %v", err)
	}
	if hits.Load() != providerBreakerThreshold {
		t.Errorf("hits = %d", hits.Load())
	}
}
