package cmd

// Fourth E3 core security review (2026-11-27): what a disabled person's
// channel-linked accounts can still do. A test that shows a real problem
// FAILS with a message starting "FINDING:"; a test that confirms a property
// passes.

import (
	"path/filepath"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
	"github.com/sandeepbollavaram/vortex/internal/approvals"
	"github.com/sandeepbollavaram/vortex/internal/authz"
	"github.com/sandeepbollavaram/vortex/internal/autonomy"
	"github.com/sandeepbollavaram/vortex/internal/identity"
)

// R3-4 made a disabled person's L4 automations stop, and a disabled
// person's API keys stop on the next request. A Telegram (or WhatsApp,
// Discord, Slack) account linked to that person is still "linked"
// (channelIdentity.Linked: ExternalPrincipal err == nil, status never
// looked at), so the bot still lets it in even when it is not on the
// environment allow-list (TelegramBot.allowed), and channelPersonLevel
// still returns the disabled person's own level as the run's ceiling
// (L2 here, above the L1 an unlinked sender gets). Only revoking the link
// (ExternalRevoked) refuses the sender.
func TestE3R4_Identity_DisabledPersonsChannelAccountStillLetInAtTheirLevel(t *testing.T) {
	ids, err := identity.Open(filepath.Join(t.TempDir(), "identity.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ids.Close() })
	levels, err := autonomy.Open(filepath.Join(t.TempDir(), "autonomy.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = levels.Close() })

	p, err := ids.CreatePrincipal("p-bob", authz.Person, "bob", "owner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ids.AddGrant(p.ID, authz.AgentsRun, "*", "owner", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := ids.LinkExternal(p.ID, "telegram", "4242", "owner"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := levels.Set(autonomy.KindUser, p.ID, agentevents.LevelL2, "", p.ID); err != nil {
		t.Fatal(err)
	}
	ci := channelIdentity(ids)
	lvl := channelPersonLevel(ids, levels)
	if !ci.Linked("telegram", "4242") {
		t.Fatalf("control: the active person's account isn't linked")
	}
	if err := ids.SetStatus(p.ID, identity.StatusDisabled, "owner"); err != nil {
		t.Fatal(err)
	}
	if sub, err := ids.Subject(p.ID); err == nil && sub.Active {
		t.Fatalf("control: the person is still active after SetStatus disabled")
	}
	linked := ci.Linked("telegram", "4242")
	revoked := ci.Revoked("telegram", "4242")
	level, ok := lvl("telegram", "4242")
	if linked && !revoked {
		t.Errorf("FINDING: the Telegram account linked to a DISABLED person is still treated as linked (Linked=%v, Revoked=%v): "+
			"the bot lets it in without the allow-list, and its run ceiling is the disabled person's own level %q (ok=%v), "+
			"not the unlinked default L1. Disabling a person doesn't stop their channel accounts", linked, revoked, level, ok)
	}

	// Their channel approvals, by contrast, are refused: the authorizer
	// checks the person through authz.Decide (inactive).
	authzr := approvalAuthorizer(ids, false)
	_, derr := authzr(t.Context(), approvals.Approval{ID: "a1", SessionID: "telegram:4242"},
		approvals.Decider{Channel: "telegram", External: "4242"})
	if derr == nil {
		t.Errorf("FINDING: a disabled person's channel account decided an approval")
	}
}
