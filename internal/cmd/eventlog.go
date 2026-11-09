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
	b, err := json.Marshal(cp)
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
