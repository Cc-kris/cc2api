package service

import (
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
)

func (s *BillingService) initGrokTextFallbackPricing() {
	for _, card := range []struct {
		id                   string
		input, cache, output float64
		longMultiplier       float64
	}{
		{"grok-4.5", 2e-6, .3e-6, 6e-6, 2},
		{"grok-4.6", 2e-6, .5e-6, 6e-6, 2},
		{"grok-4.3", 1.25e-6, .2e-6, 2.5e-6, 2},
		{"grok-4.20", 1.25e-6, .2e-6, 2.5e-6, 2},
		{"grok-3-mini", .3e-6, .075e-6, .5e-6, 0},
		{"grok-3-mini-fast", .6e-6, .15e-6, 4e-6, 0},
		{"grok-build-0.1", 1e-6, .2e-6, 2e-6, 2},
	} {
		pricing := &ModelPricing{InputPricePerToken: card.input, CacheReadPricePerToken: card.cache, OutputPricePerToken: card.output}
		if card.longMultiplier > 0 {
			pricing.LongContextInputThreshold = 200000
			pricing.LongContextInputMultiplier = card.longMultiplier
			pricing.LongContextOutputMultiplier = card.longMultiplier
			pricing.LongContextThresholdInclusive = true
		}
		s.fallbackPrices[card.id] = pricing
	}
}

func grokPricingNativeID(model string) string {
	return strings.TrimSpace(lastSegment(strings.ToLower(xai.StripGrokProviderPrefix(model))))
}

// grokPricingLookup recognizes Grok IDs before generic fuzzy catalog matching.
// Media can have an exact catalog price but never inherits a text price card.
func grokPricingLookup(native string) (canonical, card string, grok bool) {
	if native != "grok" && !strings.HasPrefix(native, "grok-") && !strings.HasPrefix(native, "imagine") && !strings.HasPrefix(native, "composer-") {
		return "", "", false
	}
	// Vision is intentionally not a marker: multimodal chat still uses tokens.
	for _, marker := range []string{"imagine", "image", "video", "audio", "voice", "speech", "tts", "transcribe", "realtime"} {
		if strings.Contains(native, marker) {
			return "", "", true
		}
	}
	canonical = xai.ResolveGrokTextResponsesModelID(native)
	switch canonical {
	case "grok-4.7-build-fast", "grok-4.7-fast":
		return canonical, "grok-4.7-fast", true
	case "grok-4.20", "grok-4.20-0309-reasoning", "grok-4.20-0309-non-reasoning", "grok-4.20-multi-agent-0309":
		return canonical, "grok-4.20", true
	case "grok-composer-2.5-fast":
		return canonical, "grok-build-0.1", true
	case "grok-4.3", "grok-4.5", "grok-4.6", "grok-4.7", "grok-3-mini", "grok-3-mini-fast", "grok-build-0.1":
		return canonical, canonical, true
	}
	if id, ok := strings.CutPrefix(native, "grok-"); ok && id != "" && id[0] >= '0' && id[0] <= '9' {
		return "", xai.DefaultTextModel, true
	}
	if strings.HasPrefix(native, "grok-build") || strings.HasPrefix(native, "grok-composer") || strings.HasPrefix(native, "composer-") {
		return "", xai.DefaultTextModel, true
	}
	return "", "", true
}
