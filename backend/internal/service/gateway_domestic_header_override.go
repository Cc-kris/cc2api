package service

import (
	"context"
	"net/http"
)

// resolveDomesticAnthropicBeta includes domestic account overrides before body
// sanitization and applies the same beta policy to the configured value.
func (s *GatewayService) resolveDomesticAnthropicBeta(ctx context.Context, account *Account, modelID, beta string, shouldSet bool) (string, bool, error) {
	if account == nil || !isDomesticOpenAICompatiblePlatform(account.Platform) {
		return beta, shouldSet, nil
	}
	override, ok := account.HeaderOverrideValue("anthropic-beta")
	if !ok {
		return beta, shouldSet, nil
	}
	policy := s.evaluateBetaPolicy(ctx, override, account, modelID)
	if policy.blockErr != nil {
		return "", false, policy.blockErr
	}
	filteredBeta := stripBetaTokensWithSet(override, mergeDropSets(policy.filterSet))
	return filteredBeta, filteredBeta != "", nil
}

// Apply ordinary overrides before restoring the beta used to sanitize the body.
func applyDomesticAnthropicHeaderOverrides(headers http.Header, account *Account, beta string, shouldSet bool) {
	headers.Del("anthropic-beta")
	account.ApplyHeaderOverrides(headers)
	// 覆写可能写入小写 wire key；不能让被过滤的 beta 绕过正文净化策略。
	if headers.Get("anthropic-beta") == "" {
		delete(headers, "anthropic-beta")
	}
	if shouldSet {
		setHeaderRaw(headers, "anthropic-beta", beta)
	}
}
