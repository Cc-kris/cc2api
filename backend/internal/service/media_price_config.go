package service

import (
	"fmt"
	"math"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/shopspring/decimal"
)

// ValidateGroupAudioPriceDecimal validates a parsed decimal price for a DECIMAL(20,8)
// Grok Voice audio price column (nonnegative, at most 12 integer and 8 fractional digits).
func ValidateGroupAudioPriceDecimal(field string, price *decimal.Decimal) error {
	if price == nil || price.IsZero() {
		return nil
	}
	// Inspect the coefficient rather than rescaling unchecked JSON exponents.
	digits := price.Coefficient().String()
	exp := int64(price.Exponent())
	if price.IsNegative() || int64(len(digits))+exp > 12 || exp+int64(len(digits)-len(strings.TrimRight(digits, "0"))) < -8 {
		return infraerrors.BadRequest("INVALID_AUDIO_PRICE", fmt.Sprintf("%s must be nonnegative with at most 12 integer and 8 fractional digits", field))
	}
	return nil
}

// ValidateGroupAudioPrice validates a float64 audio price pointer for nonnegativity,
// finiteness, and DECIMAL(20,8) range/precision compatibility.
func ValidateGroupAudioPrice(field string, price *float64) error {
	if price == nil {
		return nil
	}
	v := *price
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return infraerrors.BadRequest("INVALID_AUDIO_PRICE", fmt.Sprintf("%s must be a finite nonnegative number", field))
	}
	if v == 0 {
		return nil
	}
	dec := decimal.NewFromFloat(v)
	return ValidateGroupAudioPriceDecimal(field, &dec)
}

func cloneAudioPrice(price *float64) *float64 {
	if price == nil {
		return nil
	}
	v := *price
	if v == 0 {
		v = 0
	}
	return &v
}

func videoPriceConfigFromAPIKey(apiKey *APIKey) *VideoPriceConfig {
	if apiKey == nil || apiKey.Group == nil {
		return nil
	}
	return &VideoPriceConfig{
		Price480P:   apiKey.Group.VideoPrice480P,
		Price720P:   apiKey.Group.VideoPrice720P,
		Price1080P:  apiKey.Group.VideoPrice1080P,
		ModelPrices: apiKey.Group.VideoModelPrices,
	}
}

func apiKeyHasConfiguredVideoPrice(apiKey *APIKey, resolution string) bool {
	return apiKey != nil && apiKey.Group != nil && apiKey.Group.GetVideoPrice(resolution) != nil
}

func groupAudioPriceConfigFromAPIKey(apiKey *APIKey) *audioPriceConfig {
	if apiKey == nil || apiKey.Group == nil {
		return nil
	}
	g := apiKey.Group
	return &audioPriceConfig{
		RealtimePerMin: g.AudioRealtimePricePerMin,
		TTSPerMChars:   g.AudioTTSPricePerMillionChars,
		STTPerHour:     g.AudioSTTPricePerHour,
	}
}
