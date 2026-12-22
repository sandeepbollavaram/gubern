package api

// E3 core security review (2026-11-27): decision D19 (consequential actions
// fail closed when their audit record can't be written) across operator
// routes that widen authority. Doc 30 §5: "a missing class defaults to
// required".

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/autonomy"
)

func TestE3_D19_AuthorityWideningRoutesRunWithAuditDown(t *testing.T) {
	f := newAuthzFixture(t)
	st, err := autonomy.Open(filepath.Join(t.TempDir(), "autonomy.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	f.s.SetAutonomyStore(st)
	_, owner := f.principal(t, authz.Person, "owner")
	pcCookie := f.atPCSession(t, owner) // signing in is recorded too (R2-5): before the audit breaks
	brokenAudit(t, f.s)

	cases := []struct{ name, method, path, body string }{
		{"issue an admin API key", http.MethodPost, "/api/keys", `{"user_id":"e3-new","roles":["admin"],"description":"e3"}`},
		{"create a device pairing code", http.MethodPost, "/api/pairing", `{"purpose":"device","label":"e3 phone"}`},
		{"raise a chat to L2", http.MethodPut, "/api/autonomy", `{"session_id":"e3-d19","level":"L2","confirm":true}`},
		{"raise the person's level", http.MethodPut, "/api/autonomy", `{"scope":"person","level":"L2","confirm":true}`},
		{"create an L3 autonomous grant", http.MethodPost, "/api/autonomy/grants", `{"level":"L3","session_id":"e3-d19g","task":"tidy","operations":["write_file"],"network":"off","minutes":10,"token_budget":50000,"max_steps":10,"confirm":true}`},
	}
	var ran []string
	for _, c := range cases {
		rec := f.do(c.method, c.path, owner, c.body)
		if c.path == "/api/autonomy/grants" {
			rec = f.atPCWith(pcCookie, c.method, c.path, c.body) // grants: at the PC only (F4)
		}
		if rec.Code < 300 {
			ran = append(ran, c.name+" ("+c.method+" "+c.path+" = "+http.StatusText(rec.Code)+")")
		} else if !strings.Contains(rec.Body.String(), "audit-unavailable") {
			t.Logf("%s: %d %s (refused for another reason)", c.name, rec.Code, strings.TrimSpace(rec.Body.String()))
		}
	}
	if len(ran) > 0 {
		t.Errorf("FINDING: with the audit log unwritable these authority-widening operations still ran, recorded only best-effort (s.audit, not s.requireAudit):\n  %s",
			strings.Join(ran, "\n  "))
	}
}
