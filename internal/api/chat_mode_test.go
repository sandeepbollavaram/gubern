package api

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/authz"
)

// modeRuntime records the mode each submitted message ran with.
type modeRuntime struct {
	multiRuntime
	mu   sync.Mutex
	seen []string
}

func (m *modeRuntime) Submit(ctx context.Context, msg, sid string) (<-chan string, error) {
	m.mu.Lock()
	m.seen = append(m.seen, agentevents.ModeFrom(ctx))
	m.mu.Unlock()
	return m.multiRuntime.Submit(ctx, msg, sid)
}

func (m *modeRuntime) last() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.seen) == 0 {
		return ""
	}
	return m.seen[len(m.seen)-1]
}

// R3: the server sets and remembers each chat's mode; the run gets it in its
// context, where the agents package enforces it.
func TestChatMode_SetRememberedAndValidated(t *testing.T) {
	f := newAuthzFixture(t)
	rt := &modeRuntime{}
	f.s.SetAgentRuntime(rt)
	_, opKey := f.principal(t, authz.Person, "operator")
	_, viewerKey := f.principal(t, authz.Person, "viewer")

	rec := f.do(http.MethodPost, "/api/agents/submit", opKey, `{"message":"hi","session_id":"m1","mode":"assist"}`)
	if rec.Code != http.StatusOK || rt.last() != agentevents.ModeAssist || rec.Header().Get("X-Gubern-Mode") != "assist" {
		t.Fatalf("assist: %d mode=%q header=%q %s", rec.Code, rt.last(), rec.Header().Get("X-Gubern-Mode"), rec.Body)
	}
	// The chat keeps its mode; message text can't change it.
	f.do(http.MethodPost, "/api/agents/submit", opKey, `{"message":"/agent --operate do it","session_id":"m1"}`)
	if rt.last() != agentevents.ModeAssist {
		t.Fatalf("remembered mode = %q", rt.last())
	}
	if rec := f.do(http.MethodPost, "/api/agents/submit", opKey, `{"message":"hi","session_id":"m1","mode":"admin"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown mode = %d", rec.Code)
	}
	// A new chat: Assist, autonomy level L1, unless a default is set
	// (decision D17).
	f.do(http.MethodPost, "/api/agents/submit", opKey, `{"message":"hi","session_id":"m2"}`)
	if rt.last() != agentevents.ModeAssist {
		t.Fatalf("default = %q, want assist (D17)", rt.last())
	}
	f.s.SetDefaultChatMode(agentevents.ModeOperate)
	f.do(http.MethodPost, "/api/agents/submit", opKey, `{"message":"hi","session_id":"m3"}`)
	if rt.last() != agentevents.ModeOperate {
		t.Fatalf("configured default = %q", rt.last())
	}
	// Asking for Operate without the right to run agents is refused.
	if rec := f.do(http.MethodPost, "/api/agents/submit", viewerKey, `{"message":"hi","session_id":"v1","mode":"operate"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer operate = %d", rec.Code)
	}
}

// Owner decision Q-4: autonomy_level is the canonical field. L0–L2 are
// set per chat; L3 and L4 only run under a grant (refused without one);
// unknown values and a disagreeing mode alias are refused.
func TestChatMode_AutonomyLevel(t *testing.T) {
	f := newAuthzFixture(t)
	rt := &modeRuntime{}
	f.s.SetAgentRuntime(rt)
	f.s.agentLimiter = nil // nine submits in a row; the limiter has its own tests
	_, opKey := f.principal(t, authz.Person, "operator")

	for _, c := range []struct {
		body, mode, level string
	}{
		{`{"message":"hi","session_id":"l1","autonomy_level":"L1"}`, "assist", "L1"},
		{`{"message":"hi","session_id":"l2","autonomy_level":"l2"}`, "operate", "L2"},
		{`{"message":"hi","session_id":"l3","autonomy_level":"L1","mode":"ask"}`, "ask", "L1"},
		{`{"message":"hi","session_id":"l4","autonomy_level":"L2","mode":"operate"}`, "operate", "L2"},
		// L0 Manual is enforced now (no intent restriction; the level
		// stops the model acting).
		{`{"message":"hi","session_id":"l5","autonomy_level":"L0"}`, "", "L0"},
	} {
		rec := f.do(http.MethodPost, "/api/agents/submit", opKey, c.body)
		if rec.Code != http.StatusOK || rt.last() != c.mode || rec.Header().Get("X-Gubern-Autonomy-Level") != c.level {
			t.Fatalf("%s: %d mode=%q level=%q %s", c.body, rec.Code, rt.last(), rec.Header().Get("X-Gubern-Autonomy-Level"), rec.Body)
		}
	}
	for _, body := range []string{
		`{"message":"hi","session_id":"x3","autonomy_level":"L3"}`,
		`{"message":"hi","session_id":"x4","autonomy_level":"L4"}`,
		`{"message":"hi","session_id":"x5","autonomy_level":"L9"}`,
		`{"message":"hi","session_id":"x6","autonomy_level":"L1","mode":"operate"}`,
	} {
		before := rt.last()
		if rec := f.do(http.MethodPost, "/api/agents/submit", opKey, body); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d, want 400", body, rec.Code)
		}
		if rt.last() != before {
			t.Fatalf("%s: a refused level still ran", body)
		}
	}
}
