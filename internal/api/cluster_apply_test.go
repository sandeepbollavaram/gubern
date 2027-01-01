package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// On a single node the internal cluster route doesn't exist; in cluster mode
// it hands the request to the cluster's handler (which checks the HMAC).
func TestClusterApply_OnlyInClusterMode(t *testing.T) {
	s, _ := newAuthedAgentServer(t, stubRuntime{})
	post := func() *httptest.ResponseRecorder {
		req, _ := http.NewRequest(http.MethodPost, "/internal/cluster/apply", strings.NewReader(`{}`))
		req.RemoteAddr = "10.0.0.9:5555"
		return serve(s, req)
	}
	if rec := post(); rec.Code != http.StatusNotFound {
		t.Fatalf("single node: %d, want 404", rec.Code)
	}
	called := false
	s.SetClusterApplyHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusUnauthorized)
	}))
	if rec := post(); rec.Code != http.StatusUnauthorized || !called {
		t.Fatalf("cluster mode: %d (called %v), want the cluster handler's answer", rec.Code, called)
	}
	s.SetClusterApplyHandler(nil)
	if rec := post(); rec.Code != http.StatusNotFound {
		t.Fatalf("after unset: %d, want 404", rec.Code)
	}
}
