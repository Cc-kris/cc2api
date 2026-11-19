package service

import (
	"fmt"
	"strings"
)

var errGrokMediaPricingUnavailable = fmt.Errorf("Grok media: %w", ErrModelPricingUnavailable)

// Vision is intentionally not a marker: multimodal chat still uses tokens.
func hasGrokMediaPricingMarker(native string) bool {
	for _, marker := range []string{"imagine", "image", "video", "audio", "voice", "speech", "tts", "transcribe", "realtime"} {
		if strings.Contains(native, marker) {
			return true
		}
	}
	return false
}

func isGrokMediaPricingModel(model string) bool {
	native := grokPricingNativeID(model)
	_, _, grok := grokPricingLookup(native)
	return grok && hasGrokMediaPricingMarker(native)
}

func (s *BillingService) strictGrokImageCost(model, tier string, count int, group *ImagePriceConfig, multiplier float64) (*CostBreakdown, error) {
	if price := configuredImageUnitPrice(tier, group); price != nil {
		return grokMediaUnitCost(*price, count, multiplier, BillingModeImage), nil
	}
	if price, ok := getDefaultGrokImagineImagePrice(model, tier); ok {
		return grokMediaUnitCost(price, count, multiplier, BillingModeImage), nil
	}
	if s.pricingService != nil {
		// Use only exact catalog unit prices; fuzzy matches and the generic
		// Gemini image rate are not evidence of a Grok media price.
		if p := s.pricingService.exactGrokImagePricing(model); p != nil && p.OutputCostPerImage > 0 {
			return grokMediaUnitCost(scaleImageUnitPrice(p.OutputCostPerImage, tier), count, multiplier, BillingModeImage), nil
		}
	}
	return nil, fmt.Errorf("%w for image model %s", errGrokMediaPricingUnavailable, model)
}

func (s *PricingService) exactGrokImagePricing(model string) *LiteLLMModelPricing {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if p := s.pricingData[strings.ToLower(strings.TrimSpace(model))]; p != nil {
		return p
	}
	return s.pricingData[grokPricingNativeID(model)]
}

func (s *BillingService) strictGrokVideoCost(model, resolution string, count, duration int, group *VideoPriceConfig, multiplier float64) (*CostBreakdown, error) {
	if price := group.configuredVideoUnitPrice(model, resolution); price != nil {
		return grokMediaUnitCost(*price, count*duration, multiplier, BillingModeVideo), nil
	}
	if price, ok := getDefaultGrokImagineVideoPrice(model, resolution); ok {
		return grokMediaUnitCost(price, count*duration, multiplier, BillingModeVideo), nil
	}
	return nil, fmt.Errorf("%w for video model %s", errGrokMediaPricingUnavailable, model)
}

func grokMediaUnitCost(unit float64, count int, multiplier float64, mode BillingMode) *CostBreakdown {
	total := unit * float64(count)
	if multiplier < 0 {
		multiplier = 0
	}
	return &CostBreakdown{TotalCost: total, ActualCost: total * multiplier, BillingMode: string(mode)}
}

// grokMediaChannelUnitPrice distinguishes an explicitly free tier from a
// channel rule that has no price for the request. Legacy pricing is unchanged.
func grokMediaChannelUnitPrice(resolved *ResolvedPricing, tier string, tokens UsageTokens) (float64, bool) {
	for _, entry := range resolved.RequestTiers {
		if tier != "" && entry.TierLabel == tier && entry.PerRequestPrice != nil {
			return *entry.PerRequestPrice, true
		}
	}
	total := tokens.InputTokens + tokens.CacheReadTokens
	for _, entry := range resolved.RequestTiers {
		if entry.TierLabel == "" && entry.PerRequestPrice != nil && total > entry.MinTokens && (entry.MaxTokens == nil || total <= *entry.MaxTokens) {
			return *entry.PerRequestPrice, true
		}
	}
	return resolved.DefaultPerRequestPrice, resolved.DefaultPerRequestPricePresent
}

func hasGrokMediaTokenPrice(p *ModelPricing) bool {
	if p == nil {
		return false
	}
	if p.Presence != nil && *p.Presence != (ModelPricingPresence{}) {
		return true
	}
	return p.InputPricePerToken != 0 || p.OutputPricePerToken != 0 || p.CacheReadPricePerToken != 0 ||
		p.CacheCreationPricePerToken != 0 || p.ImageInputPricePerToken != 0 || p.ImageOutputPricePerToken != 0 ||
		p.InputPricePerTokenPriority != 0 || p.OutputPricePerTokenPriority != 0 || p.CacheReadPricePerTokenPriority != 0 ||
		p.CacheCreation5mPrice != 0 || p.CacheCreation1hPrice != 0
}
