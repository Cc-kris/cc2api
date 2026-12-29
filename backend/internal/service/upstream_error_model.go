package service

import (
	"context"
	"log/slog"
	"strings"
	"time"
)

type upstreamErrorModelKey struct{}
type upstreamErrorCanonicalModelKey struct{}
type upstreamErrorOutcomeKey struct{}
type upstreamErrorOutcome struct{ modelOnly bool }

func withUpstreamErrorRequestedModel(ctx context.Context, requestedModel string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if model := strings.TrimSpace(requestedModel); model != "" {
		return context.WithValue(ctx, upstreamErrorModelKey{}, model)
	}
	return ctx
}

func withUpstreamErrorCanonicalModel(ctx context.Context, canonicalModel string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if model := strings.TrimSpace(canonicalModel); model != "" {
		return context.WithValue(ctx, upstreamErrorCanonicalModelKey{}, model)
	}
	return ctx
}

func upstreamErrorCanonicalModel(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	model, _ := ctx.Value(upstreamErrorCanonicalModelKey{}).(string)
	return strings.TrimSpace(model)
}

func upstreamErrorModelContext(ctx context.Context, models []string) context.Context {
	if len(models) > 0 && strings.TrimSpace(models[0]) != "" {
		return withUpstreamErrorRequestedModel(ctx, models[0])
	}
	return ctx
}
func upstreamErrorRequestedModel(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	model, _ := ctx.Value(upstreamErrorModelKey{}).(string)
	return strings.TrimSpace(model)
}

func upstreamErrorModel(ctx context.Context, account *Account) string {
	if canonical := upstreamErrorCanonicalModel(ctx); canonical != "" {
		return canonical
	}
	model := upstreamErrorRequestedModel(ctx)
	if account != nil && model != "" {
		model = account.GetMappedModel(model)
	}
	return strings.TrimSpace(model)
}

// Only explicit model-scoped evidence may isolate a model automatically. Generic
// permission failures still use the existing account policy.
func (s *RateLimitService) handleModelScopedUpstreamError(ctx context.Context, account *Account, status int, body []byte) bool {
	if isOpenAICodexPlanGatedModelError(status, body) {
		return false
	}
	model := upstreamErrorModel(ctx, account)
	if model == "" {
		return false
	}
	code := normalizeUpstreamErrorCode(extractUpstreamErrorCode(body))
	if isExplicitAuthErrorCode(code) {
		return false
	}
	rawMessage := strings.TrimSpace(extractUpstreamErrorMessage(body))
	message := strings.ToLower(rawMessage)
	unsupported := (status == 400 || status == 404) && (isExplicitModelNotFoundCode(code) ||
		matchesUpstreamModelNotFoundMessage(rawMessage))
	policy := status == 403 && (code == "model_access_denied" || code == "model_not_allowed" || strings.Contains(message, "not allowed to access this model"))
	if !unsupported && !policy {
		return false
	}
	until := time.Now().Add(15 * time.Minute)
	if err := s.accountRepo.SetModelRateLimit(ctx, account.ID, model, until); err != nil {
		slog.Warn("model_scoped_upstream_error_set_model_rate_limit_failed",
			"account_id", account.ID,
			"model", model,
			"status_code", status,
			"error", err)
		return false
	}
	s.notifyModelCooldownPersisted(ctx, account.ID)
	if outcome, _ := ctx.Value(upstreamErrorOutcomeKey{}).(*upstreamErrorOutcome); outcome != nil {
		outcome.modelOnly = true
	}
	return true
}
