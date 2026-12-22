package llm

import "context"

type followKey struct{}

// WithCallFollowsCaller marks ctx so a model call made with it ends when ctx
// ends (cancelled, or its deadline passes). The gateway otherwise detaches a
// call from its caller, so a client navigating away can't abort a slow
// provider mid-answer. An agent run and a model evaluation are different:
// when a run is cancelled or stopped, or an evaluation case runs out of time,
// the call must not go on for minutes holding its connection and goroutine
// (FG-5).
func WithCallFollowsCaller(ctx context.Context) context.Context {
	return context.WithValue(ctx, followKey{}, true)
}

// CallFollowsCaller reports whether ctx was marked by WithCallFollowsCaller.
func CallFollowsCaller(ctx context.Context) bool {
	v, _ := ctx.Value(followKey{}).(bool)
	return v
}
