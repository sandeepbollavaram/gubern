package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/autonomy"
)

// levelRuntime records what each submitted run carried.
type levelRuntime struct {
	multiRuntime
	mu   sync.Mutex
	runs []levelSeen
}

type levelSeen struct{ msg, level, mode, grant, workspace string }

func (m *levelRuntime) Submit(ctx context.Context, msg, sid string) (<-chan string, error) {
	g, _ := agentevents.GrantFrom(ctx)
	id := ""
	if g != nil {
		id = g.ID
	}
	m.mu.Lock()
	m.runs = append(m.runs, levelSeen{msg, agentevents.LevelFrom(ctx), agentevents.ModeFrom(ctx), id, agentevents.WorkspaceFrom(ctx)})
	m.mu.Unlock()
	ch := make(chan string)
	close(ch)
	return ch, nil
}

func (m *levelRuntime) last() levelSeen {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.runs) == 0 {
		return levelSeen{}
	}
	return m.runs[len(m.runs)-1]
}

func autonomyFixture(t *testing.T) (*authzFixture, *levelRuntime, *autonomy.Store) {
	t.Helper()
	f := newAuthzFixture(t)
	rt := &levelRuntime{}
	f.s.SetAgentRuntime(rt)
	f.s.agentLimiter = nil
	st, err := autonomy.Open(filepath.Join(t.TempDir(), "autonomy.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	f.s.SetAutonomyStore(st)
	return f, rt, st
}

const grantBody = `{"level":"L3","session_id":"g1","task":"fix the build","operations":["write_file"],"network":"off",
"token_budget":50000,"max_steps":10,"max_depth":1,"max_fanout":1,"minutes":30,"confirm":true}`

// The server decides the level; the card reads what it computed.
func TestAutonomy_GetAndChange(t *testing.T) {
	f, rt, _ := autonomyFixture(t)
	_, key := f.principal(t, authz.Person, "operator")
	rec := f.do(http.MethodGet, "/api/autonomy?session_id=c1", key, "")
	var v autonomyView
	_ = json.Unmarshal(rec.Body.Bytes(), &v)
	if rec.Code != http.StatusOK || v.Level != "L1" || v.Source != "server" || len(v.Capabilities.Free) == 0 || len(v.Levels) != 5 {
		t.Fatalf("default view = %d %+v", rec.Code, v)
	}
	// Raising needs the confirm the card sends after showing what it means.
	f.do(http.MethodPost, "/api/agents/submit", key, `{"message":"hi","session_id":"c1"}`) // claims the chat
	if rec := f.do(http.MethodPut, "/api/autonomy", key, `{"session_id":"c1","level":"L2"}`); rec.Code != http.StatusConflict {
		t.Fatalf("raise without confirm = %d", rec.Code)
	}
	if rec := f.do(http.MethodPut, "/api/autonomy", key, `{"session_id":"c1","level":"L2","confirm":true}`); rec.Code != http.StatusOK {
		t.Fatalf("raise = %d %s", rec.Code, rec.Body)
	}
	f.do(http.MethodPost, "/api/agents/submit", key, `{"message":"hi","session_id":"c1"}`)
	if l := rt.last(); l.level != "L2" || l.mode != "operate" {
		t.Fatalf("the stored level didn't apply: %+v", l)
	}
	// Lowering needs no confirmation; L3 isn't a setting.
	if rec := f.do(http.MethodPut, "/api/autonomy", key, `{"session_id":"c1","level":"L0"}`); rec.Code != http.StatusOK {
		t.Fatalf("lower = %d", rec.Code)
	}
	if rec := f.do(http.MethodPut, "/api/autonomy", key, `{"session_id":"c1","level":"L3","confirm":true}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("L3 as a setting = %d", rec.Code)
	}
	f.do(http.MethodPost, "/api/agents/submit", key, `{"message":"hi","session_id":"c1"}`)
	if l := rt.last(); l.level != "L0" {
		t.Fatalf("after lowering: %+v", l)
	}
	// Another person's chat can't be changed.
	_, other := f.principal(t, authz.Person, "operator")
	if rec := f.do(http.MethodPut, "/api/autonomy", other, `{"session_id":"c1","level":"L2","confirm":true}`); rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
		t.Fatalf("another person's chat = %d", rec.Code)
	}
}

// Forged and changed requests: L3/L4 never without a grant; a grant runs
// only its exact task, in its chat, for its person, once; revoked grants
// stop; a device can't create one.
func TestAutonomy_GrantsAgainstForgery(t *testing.T) {
	f, rt, _ := autonomyFixture(t)
	_, key := f.principal(t, authz.Person, "operator")
	_, mallory := f.principal(t, authz.Person, "operator")
	for _, body := range []string{
		`{"message":"x","session_id":"g1","autonomy_level":"L3"}`,
		`{"message":"x","session_id":"g1","autonomy_level":"L4"}`,
		`{"message":"x","session_id":"g1","autonomy_level":"L9"}`,
	} {
		if rec := f.do(http.MethodPost, "/api/agents/submit", key, body); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s = %d", body, rec.Code)
		}
	}
	f.do(http.MethodPost, "/api/agents/submit", key, `{"message":"hi","session_id":"g1"}`) // claims g1
	if rec := f.do(http.MethodPost, "/api/autonomy/grants", key, strings.Replace(grantBody, `"confirm":true`, `"confirm":false`, 1)); rec.Code != http.StatusConflict {
		t.Fatalf("no confirm = %d", rec.Code)
	}
	if rec := f.do(http.MethodPost, "/api/autonomy/grants", key, strings.Replace(grantBody, `"token_budget":50000`, `"token_budget":99000000`, 1)); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unbounded = %d", rec.Code)
	}
	rec := f.atPCDo(t, http.MethodPost, "/api/autonomy/grants", key, grantBody)
	var out struct {
		Grant autonomy.Record `json:"grant"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != http.StatusCreated || out.Grant.ID == "" {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	id := out.Grant.ID
	for name, body := range map[string]string{
		"changed task": fmt.Sprintf(`{"message":"fix the build and delete prod","session_id":"g1","grant_id":%q}`, id),
		"other chat":   fmt.Sprintf(`{"message":"fix the build","session_id":"g2","grant_id":%q}`, id),
		"wrong level":  fmt.Sprintf(`{"message":"fix the build","session_id":"g1","grant_id":%q,"autonomy_level":"L2"}`, id),
	} {
		if rec := f.do(http.MethodPost, "/api/agents/submit", key, body); rec.Code < 400 {
			t.Errorf("%s = %d", name, rec.Code)
		}
	}
	if rec := f.do(http.MethodPost, "/api/agents/submit", mallory, fmt.Sprintf(`{"message":"fix the build","session_id":"g1","grant_id":%q}`, id)); rec.Code < 400 {
		t.Fatalf("another person used the grant: %d", rec.Code)
	}
	good := fmt.Sprintf(`{"message":"fix the build","session_id":"g1","grant_id":%q}`, id)
	if rec := f.do(http.MethodPost, "/api/agents/submit", key, good); rec.Code != http.StatusOK {
		t.Fatalf("the authorized run = %d %s", rec.Code, rec.Body)
	}
	if l := rt.last(); l.level != "L3" || l.grant != id || !strings.HasPrefix(l.msg, "/agent ") {
		t.Fatalf("the run carried %+v", l)
	}
	if rec := f.do(http.MethodPost, "/api/agents/submit", key, good); rec.Code != http.StatusForbidden {
		t.Fatalf("replay = %d", rec.Code)
	}
	// Revocation, by its owner (any device), ends a grant.
	rec = f.atPCDo(t, http.MethodPost, "/api/autonomy/grants", key, grantBody)
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec := f.do(http.MethodDelete, "/api/autonomy/grants/"+out.Grant.ID, mallory, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("revoke by someone else = %d", rec.Code)
	}
	if rec := f.do(http.MethodDelete, "/api/autonomy/grants/"+out.Grant.ID, key, ""); rec.Code != http.StatusOK {
		t.Fatalf("revoke = %d", rec.Code)
	}
	if rec := f.do(http.MethodPost, "/api/agents/submit", key, fmt.Sprintf(`{"message":"fix the build","session_id":"g1","grant_id":%q}`, out.Grant.ID)); rec.Code != http.StatusForbidden {
		t.Fatalf("revoked grant used = %d", rec.Code)
	}
}

// A service principal can't authorize autonomy; neither can a paired device.
func TestAutonomy_GrantsNeedAPersonAtThePC(t *testing.T) {
	f, _, _ := autonomyFixture(t)
	_, svc := f.principal(t, authz.Service, "operator")
	f.do(http.MethodPost, "/api/agents/submit", svc, `{"message":"hi","session_id":"g1"}`)
	if rec := f.do(http.MethodPost, "/api/autonomy/grants", svc, grantBody); rec.Code != http.StatusForbidden {
		t.Fatalf("service = %d", rec.Code)
	}
	_, adaKey := f.principal(t, authz.Person, "operator")
	code, p := f.pair(t, adaKey, `{"purpose":"device","label":"phone","scopes":["agents:run","sessions:read","approvals:decide"]}`)
	if code != http.StatusCreated {
		t.Skipf("pairing unavailable in this fixture: %d", code)
	}
	_, d := f.redeem(t, p.Code)
	devKey := d.Secret
	f.do(http.MethodPost, "/api/agents/submit", devKey, `{"message":"hi","session_id":"gd"}`)
	if rec := f.do(http.MethodPost, "/api/autonomy/grants", devKey, strings.Replace(grantBody, `"g1"`, `"gd"`, 1)); rec.Code != http.StatusForbidden {
		t.Fatalf("device = %d %s", rec.Code, rec.Body)
	}
}
