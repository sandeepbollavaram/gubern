package cmd

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agents"
	"github.com/sandeepbollavaram/vortex/internal/eventlog"
	"github.com/sandeepbollavaram/vortex/internal/llm"
	"github.com/sandeepbollavaram/vortex/internal/runs"
)

// openEventLog opens the persisted run event log beside the key store
// (milestone D). GUBERN_EVENT_RETENTION (default 168h) bounds how long ended
// runs are kept; GUBERN_RUN_DETACH_GRACE (default 2m) is how long a run with
// nobody watching keeps going before it is cancelled.
func openEventLog(keyStorePath string, log *slog.Logger) (*eventlog.Log, error) {
	return eventlog.Open(filepath.Join(filepath.Dir(keyStorePath), "events.db"), eventlog.Options{
		Retention:   envDuration(log, "GUBERN_EVENT_RETENTION", time.Hour, 365*24*time.Hour),
		DetachGrace: envDuration(log, "GUBERN_RUN_DETACH_GRACE", time.Second, 24*time.Hour),
	})
}

// envDuration reads a duration env var within [lo, hi]; 0 (the default)
// when unset or invalid.
func envDuration(log *slog.Logger, name string, lo, hi time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return 0
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < lo || d > hi {
		log.Warn("ignoring invalid duration", "env", name, "value", v)
		return 0
	}
	return d
}

// runCheckpoints stores /agent run checkpoints in the event log (Phase 3).
// In a cluster (Track P.3) each checkpoint is also replicated, so another
// node can continue the run if this one dies, and a run resumed here from
// another node finds its checkpoint in the cluster.
type runCheckpoints struct {
	log     *eventlog.Log
	cluster *runs.Node // nil on a single node
}

func (c runCheckpoints) SaveCheckpoint(runID string, cp agents.RunCheckpoint) error {
	b, err := json.Marshal(redactCheckpoint(cp))
	if err != nil {
		return err
	}
	if err := c.log.SaveCheckpoint(runID, b); err != nil {
		return err
	}
	if c.cluster != nil {
		if err := c.cluster.Checkpointed(context.Background(), runID, b); err != nil {
			slog.Default().Warn("replicating a run checkpoint failed; the run can't move from this step", "run", runID, "err", err)
		}
	}
	return nil
}

func (c runCheckpoints) LoadCheckpoint(runID string) (agents.RunCheckpoint, error) {
	b, _, err := c.log.Checkpoint(runID)
	if err != nil && c.cluster != nil {
		if rb, ok := c.cluster.Checkpoint(runID); ok {
			b, err = rb, nil
		}
	}
	if err != nil {
		return agents.RunCheckpoint{}, err
	}
	var cp agents.RunCheckpoint
	return cp, json.Unmarshal(b, &cp)
}

// redactCheckpoint returns cp with secrets removed from everything that holds
// free text (the task, every message, every tool call's arguments), so a
// checkpoint on disk or replicated to other nodes never holds a credential
// the model or a tool printed: redaction at the storage seam, like the
// events beside it. The live run is untouched (its messages are copied). A
// resumed run sees [REDACTED] where the secret was, which is all a model
// should ever see.
func redactCheckpoint(cp agents.RunCheckpoint) agents.RunCheckpoint {
	cp.Task = eventlog.Redact(cp.Task)
	cp.Check = eventlog.Redact(cp.Check)
	msgs := make([]llm.ChatMessage, len(cp.State.Messages))
	for i, m := range cp.State.Messages {
		m.Content = eventlog.Redact(m.Content)
		if len(m.ToolCalls) > 0 {
			calls := make([]llm.ToolCall, len(m.ToolCalls))
			for j, tc := range m.ToolCalls {
				tc.RawArgs = eventlog.Redact(tc.RawArgs)
				if tc.Arguments != nil {
					tc.Arguments, _ = redactValue(tc.Arguments).(map[string]any)
				}
				calls[j] = tc
			}
			m.ToolCalls = calls
		}
		msgs[i] = m
	}
	cp.State.Messages = msgs
	// Then the observed-content rule (Option 3): tool results and
	// browser/connector arguments keep their size only.
	return agents.CheckpointForStorage(cp)
}

// redactValue copies v, redacting every string in it.
func redactValue(v any) any {
	switch t := v.(type) {
	case string:
		return eventlog.Redact(t)
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[k] = redactValue(x)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = redactValue(x)
		}
		return out
	default:
		return v
	}
}
