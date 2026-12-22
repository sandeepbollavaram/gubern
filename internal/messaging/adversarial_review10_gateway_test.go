package messaging

// Re-review 10 (independent, fresh context): stored records keep what
// happened, never what the agent saw or typed (owner decision 2026-11-17,
// Option 3; doc 38 §13.14-13.16). Doc 38 §13.16 lists "gateway errors
// echoing prompt content into run outcomes" as still open. These tests drive
// the real AIGateway (an OpenAI-compatible provider on 127.0.0.1) under the
// real coordinator loop, and look at every store the run writes.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/agents"
	"github.com/sandeepbollavaram/vortex/internal/authz"
)

type rr10Audit struct {
	mu  sync.Mutex
	all []string
}

func (a *rr10Audit) Append(_ context.Context, actor, action, resource string, detail map[string]any) error {
	b, _ := json.Marshal(detail)
	a.mu.Lock()
	a.all = append(a.all, actor+" "+action+" "+resource+" "+string(b))
	a.mu.Unlock()
	return nil
}

func (a *rr10Audit) text() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return strings.Join(a.all, "\n")
}

// rr10EchoProvider is an OpenAI-compatible endpoint: its first answer asks
// for read_file on notes.txt; every later request is refused with a 400
// whose body quotes the last message it was sent (the way validation and
// content-filter errors of several OpenAI-compatible servers and proxies
// quote the offending input).
func rr10EchoProvider(t *testing.T) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		n++
		k := n
		mu.Unlock()
		if k == 1 {
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"","tool_calls":[{"id":"c1","type":"function",`+
				`"function":{"name":"read_file","arguments":"{\"path\":\"notes.txt\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"total_tokens":10}}`)
			return
		}
		var req struct {
			Messages []struct {
				Content any `json:"content"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(body, &req)
		last := ""
		if len(req.Messages) > 0 {
			last = fmt.Sprint(req.Messages[len(req.Messages)-1].Content)
		}
		w.WriteHeader(http.StatusBadRequest)
		msg, _ := json.Marshal(map[string]any{"error": map[string]any{
			"message": "content policy: the request was flagged. Flagged input: " + last, "type": "invalid_request_error"}})
		_, _ = w.Write(msg)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func rr10Excerpt(s, needle string, n int) string {
	i := strings.Index(s, needle)
	if i < 0 {
		if len(s) > n {
			return s[:n]
		}
		return s
	}
	lo, hi := i-n/2, i+len(needle)+n/2
	if lo < 0 {
		lo = 0
	}
	if hi > len(s) {
		hi = len(s)
	}
	return s[lo:hi]
}

// A provider error that quotes the prompt (here: the file text the agent
// just read) becomes the run's error, which reaches the signed audit log
// (agent.run.finished "error"), the stored run_outcome event, the stored
// text stream and the conversation store.
func TestRR10_GatewayErrorEchoingObservedContentIsStored(t *testing.T) {
	const canary = "RR10GWCANARY-private-notes-77120"
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "notes.txt"), []byte("salary review: "+canary+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv := rr10EchoProvider(t)
	g, err := NewAIGateway(AIGatewayConfig{Providers: []AIProvider{{Name: ProviderOpenAI, APIKey: "k", Endpoint: srv.URL, Models: []string{"m"}}}})
	if err != nil {
		t.Fatal(err)
	}
	reg := agents.NewToolRegistry()
	if err := agents.RegisterLocalTools(reg, agents.LocalFSConfig{Root: ws}); err != nil {
		t.Fatal(err)
	}
	aud := &rr10Audit{}
	c, err := agents.NewCoordinator(agents.CoordinatorConfig{Bus: agents.NewBus(), AIGateway: g, LocalTools: reg, WorkingDir: ws,
		Audit:    aud,
		Approval: func(context.Context, agents.ApprovalRequest) bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	ms, err := agents.NewMemoryStore(filepath.Join(dir, "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	c.SetMemoryStore(ms)

	var mu sync.Mutex
	var live, stored []string
	sink := func(ev agentevents.Event) {
		lb, _ := json.Marshal(ev)
		s, keep := agentevents.ForStorage(ev)
		sb, _ := json.Marshal(s)
		mu.Lock()
		live = append(live, string(lb))
		if keep {
			stored = append(stored, string(sb))
		}
		mu.Unlock()
	}
	ctx := authz.WithPrincipal(context.Background(), "owner")
	ctx = agentevents.WithMode(ctx, "operate")
	ctx = agentevents.WithSink(ctx, sink)
	reply, err := c.HandleMessageStream(ctx, "/agent summarise my notes", "web:1", func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	_ = ms.Close()
	mu.Lock()
	liveAll, storedAll := strings.Join(live, "\n"), strings.Join(stored, "\n")
	mu.Unlock()
	if !strings.Contains(liveAll, canary) {
		t.Fatalf("control: the live viewer should have seen the file text: %s", reply)
	}
	if !strings.Contains(reply, "Stopped") {
		t.Fatalf("control: the run should have stopped on the provider error: %s", reply)
	}
	db, _ := os.ReadFile(filepath.Join(dir, "memory.db"))
	wal, _ := os.ReadFile(filepath.Join(dir, "memory.db-wal"))
	var where []string
	if a := aud.text(); strings.Contains(a, canary) {
		where = append(where, "signed audit log: "+rr10Excerpt(a, canary, 200))
	}
	if strings.Contains(storedAll, canary) {
		where = append(where, "stored run events (events.db): "+rr10Excerpt(storedAll, canary, 200))
	}
	if strings.Contains(string(db)+string(wal), canary) {
		where = append(where, "conversation store (memory.db)")
	}
	if len(where) > 0 {
		t.Errorf("FINDING: a model-provider error that quotes the prompt carries observed content (here a file's text the agent read) into stored records: "+
			"doJSON puts the whole provider body (up to 4 MiB) in the error; RunLoop returns it as res.Err; handleAgentLoop emits \"Stopped: \"+err "+
			"(a stored text event and the conversation store's closing words), runOutcome uses it as the run_outcome text, and auditRun writes it "+
			"to agent.run.finished \"error\" (signed, never rewritten). Found in:\n  %s", strings.Join(where, "\n  "))
	}
}
