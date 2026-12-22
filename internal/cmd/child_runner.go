package cmd

import (
	"context"
	"sync"
)

// childRunFunc runs one orchestration task as a coordinator child run.
type childRunFunc func(ctx context.Context, agentType, task string) (string, error)

// childRunnerRef lets the orchestration router, which is built before the
// agent runtime, run its tasks as coordinator child runs once the runtime
// exists (R3 G-2). Until then (or without a runtime) it is empty and the
// router keeps its direct routes.
type childRunnerRef struct {
	mu sync.RWMutex
	fn childRunFunc
}

func (r *childRunnerRef) set(fn childRunFunc) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fn = fn
}

func (r *childRunnerRef) get() childRunFunc {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.fn
}
