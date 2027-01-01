package authz

import "context"

// The authorized principal, carried to handlers outside internal/api (for
// example Studio, whose audit entries must name the person, not "studio").
// Only internal/api sets it, after authorization; code that reads it treats
// an empty value as "unknown", never as a grant.

type principalCtxKey struct{}

// WithPrincipal returns ctx carrying the authorized principal id.
func WithPrincipal(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, principalCtxKey{}, id)
}

// PrincipalFrom returns the principal id set by WithPrincipal, or "".
func PrincipalFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(principalCtxKey{}).(string)
	return id
}
