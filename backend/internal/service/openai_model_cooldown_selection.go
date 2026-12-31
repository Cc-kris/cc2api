package service

import (
	"context"
	"fmt"
)

// Use the actual outbound model key, including compact mapping and OAuth
// normalization, rather than treating a model cooldown as an account pause.
func openAIRequestModelRateLimitedWithContext(ctx context.Context, account *Account, model string, compact bool) bool {
	if account == nil {
		return false
	}
	upstreamModel := ""
	if model != "" {
		upstreamModel = resolveOpenAIAccountUpstreamModelForRequest(account, model, compact)
		if account.isRateLimitActiveForKey(upstreamModel) {
			return true
		}
	}
	return account.Platform == PlatformOpenAI &&
		openAIImageGenerationRateLimitApplies(ctx, model, upstreamModel) &&
		account.isRateLimitActiveForKey(openAIImageGenerationRateLimitKey)
}

func openAIRequestModelRateLimited(account *Account, model string, compact bool) bool {
	return openAIRequestModelRateLimitedWithContext(context.Background(), account, model, compact)
}

// Preserve the selection error identity and compact diagnosis, while exposing
// model cooldowns to the shared HTTP error classifier. Unsupported models never
// contribute a cooldown hint; persistent support diagnosis still wins over it.
func openAISelectionModelCooldownErrorWithContext(ctx context.Context, err error, accounts []Account, model string, compact bool, excluded map[int64]struct{}) error {
	count := 0
	for i := range accounts {
		a := &accounts[i]
		if _, skip := excluded[a.ID]; skip {
			continue
		}
		if a.IsOpenAI() && a.IsSchedulable() && supportsOpenAIRequestModel(a, model, compact) && openAIRequestModelRateLimitedWithContext(ctx, a, model, compact) {
			count++
		}
	}
	if count > 0 {
		return fmt.Errorf("%w (model_rate_limited=%d)", err, count)
	}
	return err
}

func openAISelectionModelCooldownError(err error, accounts []Account, model string, compact bool, excluded map[int64]struct{}) error {
	return openAISelectionModelCooldownErrorWithContext(context.Background(), err, accounts, model, compact, excluded)
}
