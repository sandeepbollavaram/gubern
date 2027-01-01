package cmd

import (
	"context"
	"errors"

	"github.com/sandeepbollavaram/vortex/internal/autonomy"
	"github.com/sandeepbollavaram/vortex/internal/identity"
	"github.com/sandeepbollavaram/vortex/internal/messaging"
)

// channelIdentity connects Telegram and WhatsApp to the identity store
// (milestone F): paired accounts are let in, revoked ones refused, and
// "/pair <code>" links the sending account to the code's person.
func channelIdentity(ids *identity.Store) messaging.ChannelIdentity {
	return messaging.ChannelIdentity{
		// An account linked to a person who was disabled is neither linked
		// nor let in: it is refused like a revoked link, in every channel
		// (E3 round 4, R4-2). Disabling a person stops their channel
		// accounts the way it stops their keys.
		Linked: func(provider, subject string) bool {
			linked, active := linkedPerson(ids, provider, subject)
			return linked && active
		},
		Revoked: func(provider, subject string) bool {
			if ids.ExternalRevoked(provider, subject) {
				return true
			}
			linked, active := linkedPerson(ids, provider, subject)
			return linked && !active
		},
		Pair: func(_ context.Context, provider, subject, code string) string {
			pr, err := ids.RedeemExternal(code, provider, subject)
			switch {
			case err == nil:
				name := pr.PrincipalID
				if p, perr := ids.Principal(pr.PrincipalID); perr == nil {
					name = p.Name
				}
				return "✅ This account is now linked to " + name + ". Messages and approvals from it act as that person."
			case errors.Is(err, identity.ErrAlreadyPaired):
				return "This account is already linked to that person."
			case errors.Is(err, identity.ErrIdentityConflict):
				return "This account is linked to someone else. Ask the owner to unlink it first."
			default:
				ids.RecordPairingFailure(provider, subject, "invalid, used or expired code")
				return "That code is invalid, used or expired."
			}
		},
	}
}

// linkedPerson reports whether the channel account is linked to a person,
// and whether that person is active.
func linkedPerson(ids *identity.Store, provider, subject string) (linked, active bool) {
	p, err := ids.ExternalPrincipal(provider, subject)
	if err != nil || p.ID == "" {
		return false, false
	}
	return true, p.Status == identity.StatusActive
}

// channelPersonLevel finds the own autonomy level of the person a channel
// account is linked to (E3 round 2, R2-8). ok is false when the account
// isn't linked or the person set no level; the runtime then caps the run
// at the default, L1, or at the channel's own level.
func channelPersonLevel(ids *identity.Store, levels *autonomy.Store) func(channel, subject string) (string, bool) {
	return func(channel, subject string) (string, bool) {
		if ids == nil || levels == nil {
			return "", false
		}
		p, err := ids.ExternalPrincipal(channel, subject)
		if err != nil || p.ID == "" || p.Status != identity.StatusActive {
			return "", false // a disabled person lends no level (R4-2)
		}
		st, ok, err := levels.Get(autonomy.KindUser, p.ID)
		if err != nil || !ok {
			return "", false
		}
		return st.Level, true
	}
}
