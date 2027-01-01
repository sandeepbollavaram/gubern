package cmd

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/audit"
	"github.com/sandeepbollavaram/vortex/internal/messaging"
	"github.com/sandeepbollavaram/vortex/internal/models"
)

// E5a stage 2: pulling and removing a local model always ask a person; only
// the approved card runs, once, after its audit record.
func TestLocalModels_OnlyAnApprovedRequestRuns(t *testing.T) {
	var pulls, deletes atomic.Int32
	var mu sync.Mutex
	var lastBody string
	ol := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		lastBody = string(b)
		mu.Unlock()
		switch r.URL.Path {
		case "/api/tags":
			_, _ = w.Write([]byte(`{"models":[{"name":"llama3:latest","size":4661224676,"modified_at":"2026-11-01T10:00:00Z"}]}`))
		case "/api/pull":
			pulls.Add(1)
			_, _ = w.Write([]byte(`{"status":"success"}`))
		case "/api/delete":
			deletes.Add(1)
		}
	}))
	defer ol.Close()
	gw, err := messaging.NewAIGateway(messaging.AIGatewayConfig{Providers: []messaging.AIProvider{{Name: messaging.ProviderOllama, Endpoint: ol.URL, Models: []string{"llama3"}}}})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	al, err := audit.NewLog(filepath.Join(dir, "audit.log"), []byte("test-key"))
	if err != nil {
		t.Fatal(err)
	}
	svc, _, err := approvals.Open(filepath.Join(dir, "approvals.db"), approvals.Options{
		Authorizer: func(_ context.Context, _ approvals.Approval, d approvals.Decider) (approvals.Decider, error) {
			return d, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = svc.Close() }()
	b := localModelsBackend{gw: gw, approvals: svc, audit: al, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx := context.Background()

	list, server, err := b.List(ctx)
	if err != nil || server != ol.URL || len(list.([]messaging.LocalModel)) != 1 {
		t.Fatalf("list: %v %q %v", list, server, err)
	}
	for _, bad := range []string{"", "../etc", "a b", "-rm", strings.Repeat("x", 300)} {
		if _, err := b.Request(ctx, bad, "s1", false); !errors.Is(err, models.ErrBadLocalName) {
			t.Errorf("%q: %v", bad, err)
		}
	}

	id, err := b.Request(ctx, "qwen2.5-coder:7b", "s1", false)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := svc.Get(id)
	if a.Tool != toolOllamaPull || a.Status != approvals.Pending || !strings.Contains(a.Preview, "internet") || !a.HumanRequired && a.Risk != "HIGH RISK" {
		t.Fatalf("card %+v", a)
	}
	time.Sleep(200 * time.Millisecond)
	if pulls.Load() != 0 {
		t.Fatal("a model was pulled before anyone approved")
	}
	if _, err := svc.Decide(ctx, id, approvals.Decision{Approve: true, ActionHash: a.ActionHash, Decider: approvals.Decider{PrincipalID: "owner", Channel: "api"}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the approved pull", func() bool { return pulls.Load() == 1 })
	mu.Lock()
	body := lastBody
	mu.Unlock()
	if !strings.Contains(body, `"model":"qwen2.5-coder:7b"`) {
		t.Fatalf("pulled %s", body)
	}
	// The approval is used: running it again does nothing.
	done, _ := svc.Get(id)
	b.run(done, "qwen2.5-coder:7b", server, false)
	if pulls.Load() != 1 {
		t.Fatal("an approval ran twice")
	}
	// A different model under that approval never runs.
	b.run(done, "other:1b", server, false)
	if pulls.Load() != 1 {
		t.Fatal("an approval ran for another model")
	}

	// Rejected removal: nothing deleted.
	rid, _ := b.Request(ctx, "llama3:latest", "s1", true)
	ra, _ := svc.Get(rid)
	if ra.Tool != toolOllamaRemove {
		t.Fatalf("remove card %+v", ra)
	}
	_, _ = svc.Decide(ctx, rid, approvals.Decision{Approve: false, ActionHash: ra.ActionHash, Decider: approvals.Decider{PrincipalID: "owner", Channel: "api"}})
	time.Sleep(200 * time.Millisecond)
	if deletes.Load() != 0 {
		t.Fatal("a rejected removal ran")
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "audit.log"))
	if !strings.Contains(string(raw), "models.local.pull.intent") || !strings.Contains(string(raw), "models.local.pulled") {
		t.Fatalf("audit: %s", raw)
	}
}
