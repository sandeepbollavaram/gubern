package llm

import (
	"context"
	"errors"
	"fmt"
)

type roleKey struct{}

// WithRole returns ctx naming the kind of work a model call is for
// ("code", "research", "summarize"; models.KnownRoles). The gateway uses the
// role's models, in order (E5a role models).
func WithRole(ctx context.Context, role string) context.Context {
	if role == "" {
		return ctx
	}
	return context.WithValue(ctx, roleKey{}, role)
}

// RoleFrom returns the role ctx names, or "default".
func RoleFrom(ctx context.Context) string {
	if r, ok := ctx.Value(roleKey{}).(string); ok && r != "" {
		return r
	}
	return "default"
}

// ProviderError is a model provider's error answer (E4/R10-2). Its Error()
// keeps the provider's full message for the code that inspects it (rate
// limits, unsupported tools); records use Short, because a provider can
// quote the request (what the agent saw) back in its error.
type ProviderError struct {
	Status int
	Body   string
}

func (e *ProviderError) Error() string { return fmt.Sprintf("status %d: %s", e.Status, e.Body) }

// Short is the error as records keep it.
func (e *ProviderError) Short() string {
	return fmt.Sprintf("the model provider answered HTTP %d (its message isn't kept in records)", e.Status)
}

// RecordableError is err with any provider message replaced by its short
// form, for anything that is recorded.
func RecordableError(err error) error {
	var pe *ProviderError
	if errors.As(err, &pe) {
		return errors.New(pe.Short())
	}
	return err
}
