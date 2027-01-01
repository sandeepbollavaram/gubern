package agentevents

import "context"

// ChildRun identifies a child run (R3 G-2): a task that an orchestration or
// a delegating run started as its own agent-loop run, under the same session,
// mode and decision point as its parent. Every event emitted under a child
// run carries its id and its parent's, so one stream holds the whole run
// tree and clients can group the child's steps.
type ChildRun struct {
	ID       string
	ParentID string
	// Depth is 1 for a direct child of a top-level run.
	Depth int
}

type childRunKey struct{}

// WithChildRun returns ctx marked as running child run cr.
func WithChildRun(ctx context.Context, cr ChildRun) context.Context {
	return context.WithValue(ctx, childRunKey{}, cr)
}

// ChildRunFrom returns the child run ctx is running, if any.
func ChildRunFrom(ctx context.Context) (ChildRun, bool) {
	if ctx == nil {
		return ChildRun{}, false
	}
	cr, ok := ctx.Value(childRunKey{}).(ChildRun)
	return cr, ok && cr.ID != ""
}
