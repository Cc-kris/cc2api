package service

import "context"

type basicAccountGroupRefsKey struct{}

// ContextWithBasicAccountGroupRefs requests lightweight group metadata rather than the full group graph.
func ContextWithBasicAccountGroupRefs(ctx context.Context) context.Context {
	return context.WithValue(ctx, basicAccountGroupRefsKey{}, true)
}

func BasicAccountGroupRefsFromContext(ctx context.Context) bool {
	v, _ := ctx.Value(basicAccountGroupRefsKey{}).(bool)
	return v
}

type scopedGroupFilterKey struct{}

// ScopedGroupFilter narrows a scoped list without changing its authorization predicates.
type ScopedGroupFilter struct {
	BasicOnly        bool
	SubscriptionOnly bool
}

func ContextWithScopedGroupFilter(ctx context.Context, filter ScopedGroupFilter) context.Context {
	return context.WithValue(ctx, scopedGroupFilterKey{}, filter)
}

func ScopedGroupFilterFromContext(ctx context.Context) ScopedGroupFilter {
	filter, _ := ctx.Value(scopedGroupFilterKey{}).(ScopedGroupFilter)
	return filter
}
