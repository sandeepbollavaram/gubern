package api

// Ninth E3 core security review (2026-11-28): the role matrix over every
// route, the emergency stop against connector actions, and D19 on routes
// that change what agents get. A test that shows a real problem FAILS with
// a message starting "FINDING:"; a test that confirms a property passes.

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/authz"
)

// e3r9Holds reports whether a role's template holds scope at all.
func e3r9Holds(role string, scope authz.Scope) bool {
	for _, g := range authz.Template(role, authz.Person) {
		if g.Scope == scope {
			return true
		}
	}
	return false
}

// Every route in routeScopes, called by a viewer, a readonly key and an
// operator (remote, header credential): a route whose scope the role's
// template doesn't hold must refuse with 403, whatever the body or path.
func TestE3R9_AuthZ_RoleMatrixEveryRoute(t *testing.T) {
	f := newStepFixture(t)
	f.s.SetConnectors(&fakeConnectors{secrets: map[string]string{}})
	f.s.SetSkills(&fakeSkills{disabled: map[string]bool{}})
	keys := map[string]string{}
	for _, role := range []string{"viewer", "readonly", "operator"} {
		_, keys[role] = f.principal(t, authz.Person, role)
	}
	var patterns []string
	for p := range routeScopes {
		patterns = append(patterns, p)
	}
	sort.Strings(patterns)
	var bad []string
	checked := 0
	for _, p := range patterns {
		scope := routeScopes[p]
		if scope == scopeAuthenticated {
			continue
		}
		method, path, _ := strings.Cut(p, " ")
		path = strings.NewReplacer("{id}", "x1", "{name}", "x1", "{provider}", "telegram", "{subject}", "1", "{tool}", "t", "{step}", "1").Replace(path)
		for _, role := range []string{"viewer", "readonly", "operator"} {
			if e3r9Holds(role, scope) {
				continue
			}
			body := ""
			if method != http.MethodGet && method != http.MethodDelete {
				body = `{"session_id":"sa","message":"hi","level":"L4","scopes":["system:manage"],"roles":["admin"]}`
			}
			rec := f.do(method, path, keys[role], body)
			checked++
			if rec.Code != http.StatusForbidden {
				bad = append(bad, role+" "+p+" = "+http.StatusText(rec.Code))
			}
		}
	}
	if checked < 100 {
		t.Fatalf("control: only %d role/route pairs checked", checked)
	}
	if len(bad) > 0 {
		t.Errorf("FINDING: %d role/route pairs without the route's scope were not refused with 403: %s", len(bad), strings.Join(bad, "; "))
	}
}

// countingConnectors records Reconnect calls (each starts or dials an MCP
// server).
type countingConnectors struct {
	fakeConnectors
	reconnects atomic.Int32
}

func (c *countingConnectors) Reconnect(context.Context, string) error {
	c.reconnects.Add(1)
	return nil
}

// During the emergency stop, POST /api/mcp/connectors/{id}/reconnect still
// starts (or dials) an enabled MCP server: the handler has no stop check
// and connectors aren't disconnected on halt (only browser sessions are,
// connectors_backend.go OnHalt). Tool calls are refused by the loop, but
// the server process itself runs.
func TestE3R9_Stop_MCPReconnectDuringStop(t *testing.T) {
	f := newAuthzFixture(t)
	rt := &stopRuntime{}
	f.s.SetAgentRuntime(rt)
	cc := &countingConnectors{fakeConnectors: fakeConnectors{secrets: map[string]string{}}}
	f.s.SetConnectors(cc)
	_, owner := f.principal(t, authz.Person, "owner")
	if rec := f.do(http.MethodPost, "/api/emergency-stop", owner, `{"reason":"e3r9"}`); rec.Code != http.StatusOK {
		t.Fatalf("stop = %d %s", rec.Code, rec.Body)
	}
	if !rt.EmergencyState().Stopped {
		t.Fatal("control: not stopped")
	}
	rec := f.do(http.MethodPost, "/api/mcp/connectors/web/reconnect", owner, ``)
	if cc.reconnects.Load() > 0 {
		t.Errorf("FINDING (Low): during the emergency stop POST /api/mcp/connectors/{id}/reconnect started the MCP server "+
			"(status %d, %d reconnect call); the route has no stop check and the stop leaves connectors running", rec.Code, cc.reconnects.Load())
	}
}

// D19 on routes that change what every chat gets: enabling a skill (its
// instructions enter every chat's model context) runs with the audit log
// unwritable; the outcome is recorded best-effort only.
func TestE3R9_D19_SkillEnableRunsWithAuditDown(t *testing.T) {
	f := newAuthzFixture(t)
	fs := &fakeSkills{disabled: map[string]bool{"dev-checks": true}}
	f.s.SetSkills(fs)
	_, admin := f.principal(t, authz.Person, "admin")
	brokenAudit(t, f.s)
	rec := f.do(http.MethodPost, "/api/skills/dev-checks/enable", admin, ``)
	fs.mu.Lock()
	enabled := !fs.disabled["dev-checks"]
	fs.mu.Unlock()
	if rec.Code == http.StatusOK && enabled {
		t.Errorf("FINDING (Low): POST /api/skills/{name}/enable enabled a skill with the audit log unwritable (status %d); "+
			"no intent is written first (compare mcp.tool_policy_allow.intent, R2-5)", rec.Code)
	}
}

// POST /api/notify sends a message out (Telegram and the other channels)
// and writes no audit record at all, with the audit up or down.
func TestE3R9_D19_NotifySendsWithNoAuditRecord(t *testing.T) {
	f := newAuthzFixture(t)
	sent := 0
	f.s.SetNotifier(func(_, _ string) error { sent++; return nil })
	_, operator := f.principal(t, authz.Person, "operator")
	brokenAudit(t, f.s)
	rec := f.do(http.MethodPost, "/api/notify", operator, `{"title":"x","body":"hello from e3r9"}`)
	if rec.Code == http.StatusOK && sent > 0 {
		t.Errorf("FINDING (Low): POST /api/notify (notify:send, held by every operator) sent an outward message with the audit "+
			"log unwritable (status %d); the handler records nothing, not even best-effort", rec.Code)
	}
}

// Reserved session prefixes are case-sensitive: "Slack-T1-U1" is a valid,
// claimable session id. With the SQLite conversation store this is a
// different chat; with the JSON memory fallback (memory.go, used when the
// store can't open) the history file name folds case on Windows and macOS.
func TestE3R9_Sessions_ReservedPrefixIsCaseSensitive(t *testing.T) {
	for _, id := range []string{"Slack-T1-U1", "SLACK-T1-U1", "DEVOPS", "Sandbox"} {
		if !validSessionID(id) {
			continue
		}
		if !reservedSession(id) {
			t.Logf("note: %q is a valid, unreserved session id (case variant of a reserved one)", id)
		}
	}
}
