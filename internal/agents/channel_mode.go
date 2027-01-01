package agents

import (
	"context"

	"github.com/sandeepbollavaram/vortex/internal/agentevents"
)

// Per-channel autonomy (decision D17, R3 G-14): a message that arrives from a
// communication channel (Telegram, Discord, Slack, WhatsApp) runs in that
// channel's configured mode. With nothing configured it is Assist, autonomy
// level L1: it reads and prepares, and changes nothing. A mode the request
// already carries (set by the server, never by message text) is kept.

// SetChannelModes sets the default mode for channel messages and per-channel
// overrides (keys: telegram, discord, slack, whatsapp). Invalid or empty
// values fall back to Assist.
func (r *Runtime) SetChannelModes(def string, per map[string]string) {
	r.chanMu.Lock()
	defer r.chanMu.Unlock()
	r.chanDef = def
	r.chanPer = make(map[string]string, len(per))
	for k, v := range per {
		r.chanPer[k] = v
	}
}

// ChannelMode is the mode a message from channel runs in.
func (r *Runtime) ChannelMode(channel string) string {
	r.chanMu.RLock()
	defer r.chanMu.RUnlock()
	if m := r.chanPer[channel]; agentevents.ValidMode(m) {
		return m
	}
	if agentevents.ValidMode(r.chanDef) {
		return r.chanDef
	}
	return agentevents.ModeAssist
}

// SetChannelPersonLevel sets how a channel account's person is found: fn
// returns the own autonomy level of the person the account (subject) is
// linked to, ok false when it isn't linked or has no level of its own.
func (r *Runtime) SetChannelPersonLevel(fn func(channel, subject string) (level string, ok bool)) {
	r.chanMu.Lock()
	defer r.chanMu.Unlock()
	r.chanPerson = fn
}

// ChannelContext is ChannelContextFor with no known sender.
func (r *Runtime) ChannelContext(ctx context.Context, channel string) context.Context {
	return r.ChannelContextFor(ctx, channel, "")
}

// ChannelContextFor returns ctx carrying the mode and level for a message
// from subject on channel, unless ctx already carries a mode. The level is
// the lower of the channel's and the person's own (effective = min, D17;
// E3 round 2, R2-8): a sender linked to a person who chose L0 or L1 is
// never acted for above it, and a sender not linked to any person runs at
// the default, L1, whatever the channel allows.
func (r *Runtime) ChannelContextFor(ctx context.Context, channel, subject string) context.Context {
	if agentevents.ModeFrom(ctx) != "" {
		return ctx
	}
	mode := r.ChannelMode(channel)
	level := agentevents.LevelForMode(mode)
	r.chanMu.RLock()
	fn := r.chanPerson
	r.chanMu.RUnlock()
	ceiling := agentevents.LevelL1 // not linked to a person: the default
	if fn != nil && subject != "" {
		if l, ok := fn(channel, subject); ok {
			ceiling = l
		}
	}
	if levelRank(level) > levelRank(ceiling) {
		level = ceiling
		if mode != agentevents.ModeAsk {
			if m, err := agentevents.ModeForLevel(level); err == nil {
				mode = m
			}
		}
	}
	return agentevents.WithLevel(agentevents.WithMode(ctx, mode), level)
}

// levelRank orders the autonomy levels; an unknown level ranks lowest.
func levelRank(level string) int {
	switch level {
	case agentevents.LevelL1:
		return 1
	case agentevents.LevelL2:
		return 2
	case agentevents.LevelL3:
		return 3
	case agentevents.LevelL4:
		return 4
	}
	return 0
}
