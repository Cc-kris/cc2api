package service

import (
	"math"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
)

const (
	VideoPriceFamilyGrokImagineVideo   = "grok-imagine-video"
	VideoPriceFamilyGrokImagineVideo15 = "grok-imagine-video-1.5"
)

// Keep unknown native model families distinct. The routing normalizer groups
// some prefix matches, so use only the known aliases here without changing
// which upstream model is requested.
func CanonicalGrokImagineVideoPriceFamily(model string) string {
	model = strings.ToLower(xai.StripGrokProviderPrefix(model))
	switch model {
	case VideoPriceFamilyGrokImagineVideo, "grok-imagine-video-preview", "grok-video", "grok-video-latest":
		return VideoPriceFamilyGrokImagineVideo
	case VideoPriceFamilyGrokImagineVideo15, "grok-imagine-video-1.5-preview", "grok-video-1.5":
		return VideoPriceFamilyGrokImagineVideo15
	}
	if strings.HasPrefix(model, VideoPriceFamilyGrokImagineVideo+"-") {
		return model
	}
	return ""
}

// NormalizeVideoModelPrices validates admin input and returns owned maps. An
// empty result clears the override. Aliases may contribute different tiers but
// conflicting prices for a canonical tier are rejected, not chosen at random.
func NormalizeVideoModelPrices(in map[string]map[string]float64) (map[string]map[string]float64, error) {
	var out map[string]map[string]float64
	for model, tiers := range in {
		family := CanonicalGrokImagineVideoPriceFamily(model)
		if family == "" {
			return nil, infraerrors.BadRequest("INVALID_VIDEO_MODEL_PRICES", "video_model_prices requires a Grok Imagine video model family")
		}
		for resolution, price := range tiers {
			tier := normalizeVideoBillingResolution(resolution)
			if tier == "" || price < 0 || math.IsNaN(price) || math.IsInf(price, 0) {
				return nil, infraerrors.BadRequest("INVALID_VIDEO_MODEL_PRICES", "video_model_prices requires a valid resolution and a finite non-negative price")
			}
			if out == nil {
				out = make(map[string]map[string]float64)
			}
			if out[family] == nil {
				out[family] = make(map[string]float64)
			}
			if existing, ok := out[family][tier]; ok && existing != price {
				return nil, infraerrors.BadRequest("INVALID_VIDEO_MODEL_PRICES", "video_model_prices contains conflicting prices for the same model family and resolution")
			}
			out[family][tier] = price
		}
	}
	return out, nil
}

// LookupVideoModelPrice returns only the exact family/tier override. An
// omitted resolution uses the existing 480p default; an unknown one does not
// select any configured family tier.
func LookupVideoModelPrice(prices map[string]map[string]float64, model, resolution string) *float64 {
	if len(prices) == 0 {
		return nil
	}
	family := CanonicalGrokImagineVideoPriceFamily(model)
	if family == "" {
		return nil
	}
	tier := videoBillingOverrideTier(resolution)
	if tier == "" {
		return nil
	}
	if price, ok := prices[family][tier]; ok {
		return &price
	}
	return nil
}

func (c *VideoPriceConfig) configuredVideoUnitPrice(model, resolution string) *float64 {
	if c == nil {
		return nil
	}
	if price := LookupVideoModelPrice(c.ModelPrices, model, resolution); price != nil {
		return price
	}
	switch videoBillingOverrideTier(resolution) {
	case VideoBillingResolution480P:
		return c.Price480P
	case VideoBillingResolution720P:
		return c.Price720P
	case VideoBillingResolution1080P:
		return c.Price1080P
	}
	return nil
}

func videoBillingOverrideTier(resolution string) string {
	if strings.TrimSpace(resolution) == "" {
		return VideoBillingResolution480P
	}
	return normalizeVideoBillingResolution(resolution)
}

func cloneGroupVideoModelPrices(in map[string]map[string]float64) map[string]map[string]float64 {
	if in == nil {
		return nil
	}
	out := make(map[string]map[string]float64, len(in))
	for model, tiers := range in {
		copyTiers := make(map[string]float64, len(tiers))
		for tier, price := range tiers {
			copyTiers[tier] = price
		}
		out[model] = copyTiers
	}
	return out
}
