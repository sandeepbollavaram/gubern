package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/models"
)

// slowModels answers an evaluation only after the server's write timeout.
type slowModels struct {
	fakeModels
	wait time.Duration
}

func (s *slowModels) Evaluate(context.Context, string) (models.Evaluation, error) {
	time.Sleep(s.wait)
	return models.Evaluation{Passed: 5, Total: 5, ToolCallsOK: true}, nil
}

// A handler that calls allowLongResponse (agent replies, streams, model
// evaluation) must outlive the server's WriteTimeout through the whole
// middleware chain. A wrapper without Unwrap makes the call do nothing, and
// the response is cut off (found with a real local model, 2026-11-29).
func TestAllowLongResponse_ThroughTheMiddlewareChain(t *testing.T) {
	f := newAuthzFixture(t)
	f.s.SetModels(&slowModels{wait: 700 * time.Millisecond})
	_, owner := f.principal(t, authz.Person, "owner")
	ts := httptest.NewUnstartedServer(f.s.srv.Handler)
	ts.Config.WriteTimeout = 250 * time.Millisecond
	ts.Start()
	defer ts.Close()
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/models/evaluate", strings.NewReader(`{"model":"ollama/qwen"}`))
	req.Header.Set("Authorization", "Bearer "+owner)
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("the long response was cut off: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"passed":5`) {
		t.Fatalf("long response = %d %q %v", resp.StatusCode, body, err)
	}
}
