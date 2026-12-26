package service

import (
	"context"
	"strings"
)

// usagePricingPlatformContextKey carries the concrete provider platform for a
// composite request into detached usage-record workers. The request context is
// normally replaced by a worker timeout before pricing is resolved, so the
// account selected for the attempt supplies this immutable snapshot.
type usagePricingPlatformContextKey struct{}

func withUsagePricingPlatform(ctx context.Context, platform string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if target, ok := ResolvedTargetPlatformFromContext(ctx); ok {
		platform = target
	}
	platform = strings.ToLower(strings.TrimSpace(platform))
	if platform == "" {
		return ctx
	}
	return context.WithValue(ctx, usagePricingPlatformContextKey{}, platform)
}

// A detector or account-model match may echo the public name. Only an
// actual rewrite takes precedence over account mapping. Detached workers
// receive the explicit route through ChannelMappedModel instead of ctx.
func compositeBillingModel(ctx context.Context, public, mapped, upstream, billing, model string) string {
	public = strings.TrimSpace(public)
	if resolved, ok := ResolvedUpstreamModelFromContext(ctx); ok && strings.TrimSpace(resolved) != public {
		return strings.TrimSpace(resolved)
	}
	if mapped = strings.TrimSpace(mapped); mapped != "" && mapped != public {
		return mapped
	}
	if upstream = strings.TrimSpace(upstream); upstream != "" && upstream != public {
		return upstream
	}
	if billing = strings.TrimSpace(billing); billing != "" && billing != public {
		return billing
	}
	return strings.TrimSpace(model)
}

func usagePricingPlatformFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	platform, _ := ctx.Value(usagePricingPlatformContextKey{}).(string)
	return strings.ToLower(strings.TrimSpace(platform))
}
