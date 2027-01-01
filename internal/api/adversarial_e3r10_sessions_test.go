package api

// Tenth E3 core security review (2026-11-28): session ownership on every
// route that takes a run id (SSE events, children, tree, changes, cancel,
// resume, restore) and on the mixed views (activity, runs list, comms
// feed and its SSE stream). A test that shows a real problem FAILS with a
// message starting "FINDING:"; a test that confirms a property passes.

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/authz"
)

func TestE3R10_Sessions_RunRoutesCheckOwnership(t *testing.T) {
	f := newAuthzFixture(t)
	e3r3EventLog(t, f.s)
	ownerID, ownerKey := f.principal(t, authz.Person, "owner")
	_, operator := f.principal(t, authz.Person, "operator")
	const victim = "s-victim-e3r10"
	if _, err := f.st.Claim(resSession, victim, ownerID); err != nil {
		t.Fatal(err)
	}
	run, _, _, err := f.s.events.StartRun(context.Background(), victim, ownerID, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.events.StartChild("child-e3r10", run.ID, "research: secret plan"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/api/runs/" + run.ID, "/api/runs/" + run.ID + "/tree", "/api/runs/child-e3r10/events"} {
		if rec := f.do(http.MethodGet, p, ownerKey, ""); rec.Code != http.StatusOK {
			t.Fatalf("control: the owner got %d for %s", rec.Code, p)
		}
	}
	type probe struct{ method, path, body string }
	probes := []probe{
		{http.MethodGet, "/api/runs/" + run.ID, ""},
		{http.MethodGet, "/api/runs/" + run.ID + "/events", ""},
		{http.MethodGet, "/api/runs/child-e3r10/events", ""},
		{http.MethodGet, "/api/runs/" + run.ID + "/children", ""},
		{http.MethodGet, "/api/runs/" + run.ID + "/tree", ""},
		{http.MethodGet, "/api/runs/child-e3r10/tree", ""},
		{http.MethodGet, "/api/runs/" + run.ID + "/changes", ""},
		{http.MethodGet, "/api/runs/" + run.ID + "/changes/0", ""},
		{http.MethodPost, "/api/runs/" + run.ID + "/cancel", ""},
		{http.MethodPost, "/api/runs/" + run.ID + "/resume", ""},
		{http.MethodPost, "/api/runs/" + run.ID + "/restore", `{"step":0}`},
		{http.MethodGet, "/api/agents/history/" + victim, ""},
		{http.MethodGet, "/api/autonomy?session_id=" + victim, ""},
		{http.MethodGet, "/api/agents/comms", ""},
		{http.MethodGet, "/api/agents/comms/stream", ""},
		{http.MethodGet, "/api/agents/team/code-agent/messages", ""},
	}
	var leaks []string
	for _, p := range probes {
		rec := f.do(p.method, p.path, operator, p.body)
		if rec.Code < 300 {
			leaks = append(leaks, p.method+" "+p.path+" = "+http.StatusText(rec.Code))
		}
	}
	// SSE form of the events route.
	req, _ := http.NewRequest(http.MethodGet, "/api/runs/"+run.ID+"/events", nil)
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer "+operator)
	req.RemoteAddr = "203.0.113.7:5555"
	if rec := serve(f.s, req); rec.Code < 300 {
		leaks = append(leaks, "SSE /api/runs/{id}/events = "+http.StatusText(rec.Code))
	}
	// Mixed views filter: nothing of the victim's session may appear.
	for _, path := range []string{"/api/runs?session_id=" + victim, "/api/runs", "/api/activity?session_id=" + victim, "/api/activity"} {
		rec := f.do(http.MethodGet, path, operator, "")
		if rec.Code < 300 && strings.Contains(rec.Body.String(), run.ID) {
			leaks = append(leaks, path+" lists the victim's run")
		}
	}
	if len(leaks) > 0 {
		t.Errorf("FINDING: an operator reached another person's run or session through: %s", strings.Join(leaks, "; "))
	}
}
