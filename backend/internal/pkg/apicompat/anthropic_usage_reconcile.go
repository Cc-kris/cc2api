package apicompat

import "math"

// ReconcileAnthropicUsage folds one Anthropic usage patch into prev and returns
// the canonical Anthropic buckets. Only the four Anthropic fields come back; the
// OpenAI-style alias fields in the patch are consumed here.
//
// Presence rules:
//   - A zero or negative count is absent. It never erases a prior value.
//   - An explicit non-negative prompt_cache_miss_tokens is authoritative, zero
//     included, and sets uncached input.
//   - A positive prompt_tokens total is authoritative. Uncached input is the
//     total minus the merged cache read and creation, clamped at zero.
//   - A patch that carries no authoritative input leaves prev.InputTokens alone.
//     Hit-only and cache-only late events therefore keep the earlier input.
//
// Priority for uncached input is the explicit miss, then the prompt total, then
// the canonical input_tokens. Spec: V06-R73 and V06-AC149 (prd.md line 569,
// acceptance.md line 163) allow uncached input only from an authoritative total
// or miss bucket. Neither ranks canonical input above them.
func ReconcileAnthropicUsage(prev AnthropicUsage, patch AnthropicUsage) AnthropicUsage {
	out := AnthropicUsage{
		InputTokens:              prev.InputTokens,
		OutputTokens:             prev.OutputTokens,
		CacheReadInputTokens:     prev.CacheReadInputTokens,
		CacheCreationInputTokens: prev.CacheCreationInputTokens,
	}
	if patch.OutputTokens > 0 {
		out.OutputTokens = patch.OutputTokens
	}
	if read := anthropicPatchCacheRead(patch); read > 0 {
		out.CacheReadInputTokens = read
	}
	if patch.CacheCreationInputTokens > 0 {
		out.CacheCreationInputTokens = patch.CacheCreationInputTokens
	}

	// Order: valid explicit miss (zero included) > valid positive prompt total
	// minus the retained cache buckets > canonical positive input_tokens. A
	// hit-only patch sets none of these, so the established input is kept.
	switch {
	case patch.PromptCacheMissTokens != nil && *patch.PromptCacheMissTokens >= 0:
		out.InputTokens = *patch.PromptCacheMissTokens
	case patch.PromptTokens > 0:
		out.InputTokens = subtractClamped(
			subtractClamped(patch.PromptTokens, out.CacheReadInputTokens),
			out.CacheCreationInputTokens,
		)
	case patch.InputTokens > 0:
		out.InputTokens = patch.InputTokens
	}
	return out
}

// anthropicPatchCacheRead returns the first positive cache-read value among the
// Anthropic field and its OpenAI-style aliases, or 0 when none is positive.
// A missing alias and an explicit zero both count as absent.
func anthropicPatchCacheRead(src AnthropicUsage) int {
	if src.CacheReadInputTokens > 0 {
		return src.CacheReadInputTokens
	}
	if src.CachedTokens > 0 {
		return src.CachedTokens
	}
	if src.PromptTokensDetails != nil && src.PromptTokensDetails.CachedTokens > 0 {
		return src.PromptTokensDetails.CachedTokens
	}
	if src.PromptCacheHitTokens != nil && *src.PromptCacheHitTokens > 0 {
		return *src.PromptCacheHitTokens
	}
	return 0
}

// subtractClamped returns total-sub for non-negative inputs, clamped at zero.
func subtractClamped(total, sub int) int {
	if sub <= 0 {
		return total
	}
	if sub >= total {
		return 0
	}
	return total - sub
}

// saturatingAddTokens adds two non-negative token counts, capping at MaxInt
// instead of wrapping. Negative inputs are treated as zero.
func saturatingAddTokens(a, b int) int {
	if a < 0 {
		a = 0
	}
	if b <= 0 {
		return a
	}
	if a > math.MaxInt-b {
		return math.MaxInt
	}
	return a + b
}

// addTokens sums two token counts. It saturates only when saturate is true, so
// the default stream path keeps plain integer addition.
func addTokens(saturate bool, a, b int) int {
	if saturate {
		return saturatingAddTokens(a, b)
	}
	return a + b
}

// applyAnthropicUsagePatch reconciles the same buckets used for billing for
// opted-in streams. Legacy callers still update output on message_delta only.
func (s *AnthropicEventToResponsesState) applyAnthropicUsagePatch(patch AnthropicUsage) {
	if !s.AliasUsage {
		// Pre-alias behavior: positive Anthropic fields only, no aliases.
		if patch.InputTokens > 0 {
			s.InputTokens = patch.InputTokens
		}
		if patch.CacheReadInputTokens > 0 {
			s.CacheReadInputTokens = patch.CacheReadInputTokens
		}
		if patch.CacheCreationInputTokens > 0 {
			s.CacheCreationInputTokens = patch.CacheCreationInputTokens
		}
		return
	}
	merged := ReconcileAnthropicUsage(AnthropicUsage{
		InputTokens:              s.InputTokens,
		OutputTokens:             s.OutputTokens,
		CacheReadInputTokens:     s.CacheReadInputTokens,
		CacheCreationInputTokens: s.CacheCreationInputTokens,
	}, patch)
	s.InputTokens = merged.InputTokens
	s.OutputTokens = merged.OutputTokens
	s.CacheReadInputTokens = merged.CacheReadInputTokens
	s.CacheCreationInputTokens = merged.CacheCreationInputTokens
}
