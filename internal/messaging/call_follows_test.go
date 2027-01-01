package messaging

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/llm"
)

// An unmarked caller that goes away (a client navigating off a page) does not
// abort the provider's answer: the call is detached on purpose. A marked one
// (an agent run, an evaluation case) ends when it is cancelled (FG-5).
func TestLocalCallUnmarkedDetachesMarkedFollows(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(800 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"message":{"content":"hello"},"done_reason":"stop"}`))
	}))
	defer srv.Close()
	g, err := NewAIGateway(AIGatewayConfig{Providers: []AIProvider{{Name: ProviderOllama, Endpoint: srv.URL, Models: []string{"m"}}}})
	if err != nil {
		t.Fatal(err)
	}
	msgs := []ChatMessage{{Role: "user", Content: "hi"}}

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	if _, err := g.toolsOllama(ctx, g.cfg.Providers[0], "m", "s", msgs, nil); err != nil {
		t.Errorf("unmarked: the call was aborted by its caller going away: %v", err)
	}

	ctx2, cancel2 := context.WithCancel(llm.WithCallFollowsCaller(context.Background()))
	time.AfterFunc(100*time.Millisecond, cancel2)
	start := time.Now()
	if _, err := g.toolsOllama(ctx2, g.cfg.Providers[0], "m", "s", msgs, nil); err == nil {
		t.Error("marked: the call finished although its caller was cancelled")
	}
	if took := time.Since(start); took > 600*time.Millisecond {
		t.Errorf("marked: the call outlived its cancelled caller by %v", took)
	}
}

// A local endpoint can't redirect a call to a non-local host (FG-5).
func TestLocalClientRefusesNonLocalRedirect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://example.com/api/chat", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	g, err := NewAIGateway(AIGatewayConfig{Providers: []AIProvider{{Name: ProviderOllama, Endpoint: srv.URL, Models: []string{"m"}}}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = g.toolsOllama(context.Background(), g.cfg.Providers[0], "m", "s", []ChatMessage{{Role: "user", Content: "hi"}}, nil)
	if err == nil {
		t.Fatal("a redirect to a non-local host was followed")
	}
}
