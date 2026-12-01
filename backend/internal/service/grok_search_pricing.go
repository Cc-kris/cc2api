package service

import (
	"context"
	"fmt"
	"math"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/shopspring/decimal"
)

func ValidateGroupSearchPrice(price *decimal.Decimal) error {
	if price == nil || price.IsZero() {
		return nil
	}
	// Inspect the coefficient rather than rescaling unchecked JSON exponents.
	digits := price.Coefficient().String()
	exp := int64(price.Exponent())
	if price.IsNegative() || int64(len(digits))+exp > 12 || exp+int64(len(digits)-len(strings.TrimRight(digits, "0"))) < -8 {
		return infraerrors.BadRequest("INVALID_SEARCH_PRICE", "search_price_per_1k must be nonnegative with at most 12 integer and 8 fractional digits")
	}
	return nil
}

// GrokSearchQuote is immutable and pins both the group rate and the effective
// user multiplier before a standalone request is admitted.
type GrokSearchQuote struct {
	per1K        decimal.Decimal
	multiplier   float64
	list, charge decimal.Decimal
	count        int
	configured   bool
}

func (s *OpenAIGatewayService) usageRateMultiplier(ctx context.Context, key *APIKey, userID int64) float64 {
	multiplier := 1.0
	if s.cfg != nil {
		multiplier = s.cfg.Default.RateMultiplier
	}
	if key.GroupID != nil && key.Group != nil {
		resolver := s.userGroupRateResolver
		if resolver == nil {
			resolver = newUserGroupRateResolver(nil, nil, resolveUserGroupRateCacheTTL(s.cfg), nil, "service.openai_gateway")
		}
		return resolver.Resolve(ctx, userID, *key.GroupID, key.Group.RateMultiplier)
	}
	return multiplier
}

func (s *OpenAIGatewayService) QuoteGrokStandaloneSearch(ctx context.Context, key *APIKey, userID int64) (*GrokSearchQuote, error) {
	return newGrokSearchQuote(key.Group, s.usageRateMultiplier(ctx, key, userID), 1)
}

func newGrokSearchQuote(group *Group, multiplier float64, count int) (*GrokSearchQuote, error) {
	price := decimal.NewFromInt(5)
	configured := group != nil && group.SearchPricePer1K != nil
	if configured {
		if err := ValidateGroupSearchPrice(group.SearchPricePer1K); err != nil {
			return nil, err
		}
		if group.SearchPricePer1K.IsZero() {
			price = decimal.Zero
		} else {
			price = group.SearchPricePer1K.Round(8)
		}
	}
	if multiplier < 0 || math.IsNaN(multiplier) || math.IsInf(multiplier, 0) {
		return nil, fmt.Errorf("invalid Grok search multiplier")
	}
	list := price.Shift(-3).Mul(decimal.NewFromInt(int64(count)))
	charge := list.Mul(decimal.NewFromFloat(multiplier)).Round(UsageBillingMonetaryScale)
	if err := checkGrokSearchBillingAmount(charge, UsageBillingMonetaryScale); err != nil {
		return nil, err
	}
	if err := checkGrokSearchBillingAmount(list.Round(10), 10); err != nil {
		return nil, err
	}
	return &GrokSearchQuote{per1K: price, multiplier: multiplier, list: list, charge: charge, count: count, configured: configured}, nil
}

func checkGrokSearchBillingAmount(amount decimal.Decimal, scale int32) error {
	// Usage-log cost columns have ten integer digits and settlement rounds
	// customer debits to eight decimal places through legacy float fields.
	f := amount.InexactFloat64()
	if math.IsInf(f, 0) || amount.Abs().Cmp(decimal.New(1, 10)) >= 0 || !decimal.NewFromFloat(f).Round(scale).Equal(amount) {
		return fmt.Errorf("Grok search charge exceeds settlement precision")
	}
	return nil
}

func (q *GrokSearchQuote) Charge() float64 { return q.charge.InexactFloat64() }

func (q *GrokSearchQuote) addToUsage(log *UsageLog, cost *CostBreakdown, standalone bool) error {
	list := q.list
	charge := q.charge
	if standalone {
		cost.BillingMode = string(BillingModePerRequest)
		log.SalesPricingVersion = stringSnapshot(string(SalesPricingVersionV2))
		log.SalesPricingSource = stringSnapshot("x_search")
		log.SalesPricingEffectiveModel = stringSnapshot("x_search")
	} else {
		list = decimal.NewFromFloat(cost.TotalCost).Add(list)
		unroundedSearchCharge := q.list.Mul(decimal.NewFromFloat(q.multiplier))
		charge = decimal.NewFromFloat(cost.ActualCost).Add(unroundedSearchCharge).Round(UsageBillingMonetaryScale)
	}
	if err := checkGrokSearchBillingAmount(charge, UsageBillingMonetaryScale); err != nil {
		return err
	}
	list = list.Round(10)
	if err := checkGrokSearchBillingAmount(list, 10); err != nil {
		return err
	}
	cost.TotalCost, cost.ActualCost = list.InexactFloat64(), charge.InexactFloat64()
	log.TotalCost, log.ActualCost = cost.TotalCost, cost.ActualCost
	log.UsageListValue = &charge
	if log.SalesPricingSnapshot == nil {
		log.SalesPricingSnapshot = map[string]any{}
	}
	log.SalesPricingSnapshot["grok_search"] = map[string]any{
		"count": q.count, "price_per_1k": q.per1K.String(), "configured": q.configured,
		"list_usd": q.list.String(), "charge_usd": q.charge.StringFixed(8), "standalone": standalone,
	}
	if standalone {
		log.SalesPricingSnapshot["requested_model"] = "x_search"
		log.SalesPricingSnapshot["effective_model"] = "x_search"
		log.SalesPricingSnapshot["version"] = string(SalesPricingVersionV2)
		log.SalesPricingSnapshot["pricing_source"] = "x_search"
		log.SalesPricingSnapshot["billing_mode"] = cost.BillingMode
		log.SalesPricingSnapshot["amounts"] = map[string]string{"original_total": list.StringFixed(10), "multiplier_total": charge.StringFixed(10)}
	}
	// For mixed usage, the existing pricing snapshot's amounts still describe
	// the token component. The separate grok_search member describes the surcharge.
	return nil
}
