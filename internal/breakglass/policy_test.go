package breakglass

import (
	"errors"
	"strings"
	"testing"
)

// The mission's list, each mapped to a scope the policy must refuse.
var mustRefuse = map[string]string{
	"stop bypass":                    "system.emergency_stop.release",
	"weakening authentication":       "auth.keys.create",
	"weakening step-up":              "auth.step_up.disable",
	"at-PC credentials":              "presence.enroll",
	"owner replacement":              "identity.owner.replace",
	"privilege escalation":           "identity.grant.add",
	"autonomy escalation":            "autonomy.level.raise",
	"disabling audit verification":   "audit.verification.disable",
	"rewriting audit history":        "audit.history.rewrite",
	"changing the audit anchor":      "audit.anchor.set",
	"audit key change":               "audit.key.rotate",
	"break-glass trust config":       "breakglass.config.set",
	"break-glass policy":             "breakglass.policy",
	"modifying the security journal": "breakglass.journal.truncate",
	"protected boundary bypass":      "system.protected_boundary.write",
	"config change":                  "system.config.apply",
	"executable integrity":           "system.executable.replace",
	"release keys":                   "system.update_keys.set",
	"replay protection":              "approvals.replay.disable",
	"approval rules":                 "approvals.policy.set",
	"revoking the recovery path":     "recovery.revoke",
	"the class itself":               "audit.history",
}

func TestPolicy_NonOverridable(t *testing.T) {
	for what, scope := range mustRefuse {
		if err := CheckScope(scope); !errors.Is(err, ErrNonOverridable) || !strings.Contains(err.Error(), PolicyVersion) {
			t.Errorf("%s (%s): %v", what, scope, err)
		}
	}
	for _, ok := range []string{"proxy.restart", "file.write", "git.push", "shell", "audit_report.read", "authority.x", "auth_proxy.reload"} {
		if err := CheckScope(ok); err != nil {
			t.Errorf("%s refused: %v", ok, err)
		}
	}
	// Evasion: case, spaces, separators, empty segments, unicode.
	for _, bad := range []string{"Audit.history", " audit.history", "audit..history", "audit/history", "audit-history.x", "audit.history ", "аudit.history", "", "a.b.c.d.e.f.g.h.i"} {
		if err := CheckScope(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// Enforced in Permit (refusal journaled with the policy version) and again in
// Authorize.
func TestPolicy_EnforcedAndJournaled(t *testing.T) {
	m, _, path, c := fixture(t)
	inc, err := m.Start(owner(c))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Permit(inc.ID, hashA, "audit.history.rewrite", owner(c)); !errors.Is(err, ErrNonOverridable) {
		t.Fatalf("permit of a refused class: %v", err)
	}
	if _, err := m.Authorize(hashA, "audit.history.rewrite"); !errors.Is(err, ErrNonOverridable) {
		t.Fatalf("authorize of a refused class: %v", err)
	}
	// An ordinary class still works, and its records name the policy.
	if err := m.Permit(inc.ID, hashB, "proxy.restart", owner(c)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Authorize(hashB, "proxy.restart"); err != nil {
		t.Fatal(err)
	}
	recs, _, err := readJournal(path, testKey)
	if err != nil {
		t.Fatal(err)
	}
	var refusedWithPolicy, permittedWithPolicy, startedWithPolicy bool
	for _, r := range recs {
		switch {
		case r.Kind == "operation.refused" && r.Policy == PolicyVersion && r.Scope == "audit.history.rewrite":
			refusedWithPolicy = true
		case r.Kind == "operation.permitted" && r.Policy == PolicyVersion:
			permittedWithPolicy = true
		case r.Kind == "incident.started" && r.Policy == PolicyVersion:
			startedWithPolicy = true
		}
	}
	if !refusedWithPolicy || !permittedWithPolicy || !startedWithPolicy {
		t.Fatalf("policy not journaled: refused=%v permitted=%v started=%v", refusedWithPolicy, permittedWithPolicy, startedWithPolicy)
	}
}
