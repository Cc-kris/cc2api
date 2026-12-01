package service

import (
	"math"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/shopspring/decimal"
)

// ValidateWebSearchPricePerCall accepts nil (use the default), zero (free) and
// nonnegative USD amounts with at most 12 integer and 8 fractional digits.
// It is independent of ValidateGroupSearchPrice, which covers Grok per-1K pricing.
func ValidateWebSearchPricePerCall(price *decimal.Decimal) error {
	if price == nil || price.IsZero() {
		return nil
	}
	digits := price.Coefficient().String()
	exp := int64(price.Exponent())
	if price.IsNegative() || int64(len(digits))+exp > 12 || exp+int64(len(digits)-len(strings.TrimRight(digits, "0"))) < -8 {
		return infraerrors.BadRequest("INVALID_WEB_SEARCH_PRICE", "web_search_price_per_call must be nonnegative with at most 12 integer and 8 fractional digits")
	}
	return nil
}

// webSearchPricePerCallForGroup resolves the USD price of one alpha/search call.
// nil (or a missing group) uses the default. An explicit zero is free.
func webSearchPricePerCallForGroup(group *Group) (float64, error) {
	if group == nil || group.WebSearchPricePerCall == nil {
		return defaultOpenAIWebSearchPricePerCallUSD, nil
	}
	if err := ValidateWebSearchPricePerCall(group.WebSearchPricePerCall); err != nil {
		return 0, err
	}
	if group.WebSearchPricePerCall.IsZero() {
		return 0, nil
	}
	price := group.WebSearchPricePerCall.Round(8).InexactFloat64()
	if math.IsNaN(price) || math.IsInf(price, 0) || price < 0 {
		return 0, infraerrors.BadRequest("INVALID_WEB_SEARCH_PRICE", "web_search_price_per_call is out of range")
	}
	return price, nil
}
