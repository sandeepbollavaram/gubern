package breakglass

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// The non-overridable action policy. An emergency override exists to let
// ordinary, owner-chosen work continue while the primary audit is down. It
// must never be a way to weaken the controls that make the override safe,
// so some action classes are refused whatever an incident permits. The list
// is versioned: every incident and permit record carries PolicyVersion, so
// a reviewer knows which list was enforced.
//
// Scopes are action classes: dot-separated, lowercase, e.g. "file.write",
// "git.push", "audit.key_rotate". A scope is refused when it equals a listed
// class or sits under one ("audit.history" covers "audit.history.rewrite").
// Anything not in the scope grammar is refused, so case, whitespace or
// separators can't dodge the list.

// PolicyVersion names the list below; bump it whenever the list changes.
const PolicyVersion = "bg-policy-v1"

// NonOverridable maps each refused action class to why. Order doesn't matter.
var NonOverridable = map[string]string{
	"system.emergency_stop":     "the emergency stop can't be bypassed or released by an override",
	"auth":                      "authentication can't be weakened or changed (keys, sessions, step-up, at-PC confirmation)",
	"presence":                  "at-PC confirmation credentials can't be enrolled, replaced or revoked",
	"identity.owner":            "the owner can't be replaced",
	"identity.grant":            "privileges can't be escalated (roles, grants, scopes)",
	"autonomy.level":            "autonomy levels and grants can't be raised",
	"audit.verification":        "audit verification can't be disabled",
	"audit.history":             "audit history can't be rewritten, truncated or repaired",
	"audit.anchor":              "the audit anchor can't be changed",
	"audit.key":                 "audit signing keys can't be rotated or revoked during an override",
	"breakglass":                "the break-glass configuration, trust and policy can't be changed by an override",
	"breakglass.journal":        "the security journal can't be modified",
	"system.protected_boundary": "the protected system boundary can't be bypassed",
	"system.config":             "the active configuration can't be changed",
	"system.executable":         "the executable and its integrity controls can't be replaced",
	"system.update_keys":        "release-signing keys can't be changed",
	"approvals.replay":          "approval replay protection can't be disabled",
	"approvals.policy":          "approval rules can't be changed",
	"recovery":                  "the recovery path can't be revoked or replaced",
}

// ErrNonOverridable is returned for an action class the policy refuses.
var ErrNonOverridable = errors.New("breakglass: this kind of action can never be done under an emergency override")

var scopeRE = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*){0,7}$`)

// CheckScope applies the policy to scope. It returns ErrBadInput for a scope
// outside the grammar and ErrNonOverridable (wrapped with the reason) for a
// refused class.
func CheckScope(scope string) error {
	if len(scope) > MaxScopeLen || !scopeRE.MatchString(scope) {
		return ErrBadInput
	}
	for cls, why := range NonOverridable {
		if scope == cls || strings.HasPrefix(scope, cls+".") {
			return fmt.Errorf("%w (%s, %s): %s", ErrNonOverridable, cls, PolicyVersion, why)
		}
	}
	return nil
}
