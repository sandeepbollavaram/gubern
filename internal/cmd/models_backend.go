package cmd

import (
	"context"

	"github.com/sandeepbollavaram/vortex/internal/messaging"
	"github.com/sandeepbollavaram/vortex/internal/models"
)

// modelsBackend serves /api/models (E5a stage 1): the gateway's registry,
// and the owner's model policy, persisted in Gubern's own (protected) data
// folder and applied to the gateway when it changes.
type modelsBackend struct {
	gw    *messaging.AIGateway
	store *models.Store
}

func (b modelsBackend) Registry() []models.Entry  { return b.gw.Registry() }
func (b modelsBackend) Settings() models.Settings { return b.store.Get() }

func (b modelsBackend) Probe(ctx context.Context) (int, error) { return b.gw.ProbeLocal(ctx) }

func (b modelsBackend) Evaluate(ctx context.Context, id string) (models.Evaluation, error) {
	return b.gw.EvaluateTools(ctx, id)
}

func (b modelsBackend) SetRoles(by string, roles map[string][]string) (models.Settings, error) {
	return b.apply(by, func(s *models.Settings) { s.Roles = roles })
}

func (b modelsBackend) SetOffline(by string, on bool) (models.Settings, error) {
	return b.apply(by, func(s *models.Settings) { s.Offline = on })
}

// apply writes the change first, then gives the gateway the new policy:
// a change that couldn't be saved never takes effect.
func (b modelsBackend) apply(by string, fn func(*models.Settings)) (models.Settings, error) {
	set, err := b.store.Update(by, fn)
	if err != nil {
		return set, err
	}
	b.gw.SetModelSettings(set)
	return set, nil
}

// contextWindowOf is the context window a run's next turn can count on,
// asked before every turn (G-MEM-4): the smallest window known among the
// models that turn may be routed to (its role's candidates, in failover
// order), so a role switched, a model probed or a provider failing over
// mid-run is compiled for. When none of them is known it falls back to the
// smallest window the registry knows (the conservative choice it made
// before); 0 when nothing is known, and the compiler then drops nothing
// (G-MEM-3).
func contextWindowOf(gw *messaging.AIGateway) func(context.Context) int {
	return func(ctx context.Context) int {
		if gw == nil {
			return 0
		}
		if n := gw.ToolContextWindow(ctx); n > 0 {
			return n
		}
		smallest := 0
		for _, e := range gw.Registry() {
			if !e.Context.Known() {
				continue
			}
			n := 0
			switch v := e.Context.Value.(type) {
			case int:
				n = v
			case int64:
				n = int(v)
			case float64:
				n = int(v)
			}
			if n > 0 && (smallest == 0 || n < smallest) {
				smallest = n
			}
		}
		return smallest
	}
}
