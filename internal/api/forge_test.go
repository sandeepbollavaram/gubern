package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/auth"
	"github.com/sandeepbollavaram/vortex/internal/config"
)

// stubForge is a fake ForgeRuntime for API tests.
type stubForge struct {
	job ForgeJob
}

func (s *stubForge) Submit(_ context.Context, message, _ string, _ int64) string {
	s.job = ForgeJob{ID: "job-1", Message: message, State: "running"}
	return "job-1"
}
func (s *stubForge) Get(id string) (ForgeJob, bool) {
	if id == s.job.ID {
		return s.job, true
	}
	return ForgeJob{}, false
}
func (s *stubForge) List() []ForgeJob { return []ForgeJob{s.job} }

func newForgeServer(t *testing.T, rt ForgeRuntime) (*Server, string) {
	t.Helper()
	holder := config.NewHolder(&config.Config{})
	s := New("127.0.0.1:0", holder, "test", discardLogger())
	keys := auth.NewAPIKeyStore()
	rbac := auth.NewRBAC()
	_, secret, err := keys.Issue("u", "default", []auth.Role{auth.RoleAdmin}, "tok", 0)
	if err != nil {
		t.Fatal(err)
	}
	wireTestAuth(t, s, keys, rbac)
	s.SetForgeRuntime(rt)
	return s, secret
}

func TestForge_BuildReturnsJobID(t *testing.T) {
	s, secret := newForgeServer(t, &stubForge{})
	// At the default level (L1 Assisted) a build is refused: it writes code
	// and runs a toolchain, which needs L2 (E3 round 2, R2-6).
	req := httptest.NewRequest(http.MethodPost, "/api/forge/build",
		strings.NewReader(`{"message":"build a todo app","chat_id":5}`))
	req.Header.Set("X-API-Key", secret)
	if rec := serve(s, req); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "level-too-low") {
		t.Fatalf("at L1: status = %d %s, want 403 level-too-low", rec.Code, rec.Body)
	}
	// An owner who chose Operate (L2) as the default.
	s.SetDefaultChatMode("operate")
	req = httptest.NewRequest(http.MethodPost, "/api/forge/build",
		strings.NewReader(`{"message":"build a todo app","chat_id":5}`))
	req.Header.Set("X-API-Key", secret)
	rec := serve(s, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body)
	}
	var body struct {
		JobID  string `json:"job_id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.JobID == "" || body.Status != "started" {
		t.Errorf("response = %+v, want job_id + started", body)
	}
}

func TestForge_BuildRequiresAuth(t *testing.T) {
	s, _ := newForgeServer(t, &stubForge{})
	req := httptest.NewRequest(http.MethodPost, "/api/forge/build",
		strings.NewReader(`{"message":"x"}`))
	req.RemoteAddr = "127.0.0.1:5555" // loopback must NOT bypass
	rec := serve(s, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("build without key = %d, want 401", rec.Code)
	}
}

func TestForge_BuildRejectsEmptyMessage(t *testing.T) {
	s, secret := newForgeServer(t, &stubForge{})
	req := httptest.NewRequest(http.MethodPost, "/api/forge/build", strings.NewReader(`{"message":""}`))
	req.Header.Set("X-API-Key", secret)
	rec := serve(s, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("empty message = %d, want 400", rec.Code)
	}
}

func TestForge_StatusEndpoint(t *testing.T) {
	sf := &stubForge{}
	s, secret := newForgeServer(t, sf)
	// First submit so the job exists.
	sf.Submit(context.Background(), "x", "", 0)

	req := httptest.NewRequest(http.MethodGet, "/api/forge/status/job-1", nil)
	req.Header.Set("X-API-Key", secret)
	rec := serve(s, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var job ForgeJob
	if err := json.Unmarshal(rec.Body.Bytes(), &job); err != nil {
		t.Fatal(err)
	}
	if job.ID != "job-1" {
		t.Errorf("job id = %q, want job-1", job.ID)
	}
}

func TestForge_StatusNotFound(t *testing.T) {
	s, secret := newForgeServer(t, &stubForge{})
	req := httptest.NewRequest(http.MethodGet, "/api/forge/status/ghost", nil)
	req.Header.Set("X-API-Key", secret)
	rec := serve(s, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown job = %d, want 404", rec.Code)
	}
}

func TestForge_JobsList(t *testing.T) {
	sf := &stubForge{}
	sf.Submit(context.Background(), "x", "", 0)
	s, secret := newForgeServer(t, sf)
	req := httptest.NewRequest(http.MethodGet, "/api/forge/jobs", nil)
	req.Header.Set("X-API-Key", secret)
	rec := serve(s, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var body struct {
		Jobs []ForgeJob `json:"jobs"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Jobs) != 1 {
		t.Errorf("jobs = %d, want 1", len(body.Jobs))
	}
}

func TestForge_503WhenUnconfigured(t *testing.T) {
	holder := config.NewHolder(&config.Config{})
	s := New("127.0.0.1:0", holder, "test", discardLogger())
	// No SetForgeRuntime, no auth → localhost reaches the handlers.
	// Listing: no builds, and it says Forge isn't configured (M-8).
	req := httptest.NewRequest(http.MethodGet, "/api/forge/jobs", nil)
	req.RemoteAddr = "127.0.0.1:5555"
	rec := serve(s, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"configured":false`) || !strings.Contains(rec.Body.String(), `"jobs":[]`) {
		t.Errorf("unconfigured forge list = %d %s, want 200 with no jobs and configured false", rec.Code, rec.Body.String())
	}
	// Starting a build: 503.
	req = httptest.NewRequest(http.MethodPost, "/api/forge/build", strings.NewReader(`{"prompt":"x"}`))
	req.RemoteAddr = "127.0.0.1:5555"
	if rec := serve(s, req); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("unconfigured forge build = %d, want 503", rec.Code)
	}
}
