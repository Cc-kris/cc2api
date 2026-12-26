package service

import (
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/shopspring/decimal"
)

// Profit control (R08) admission rule:
//
//	U <= D × (1 − ProfitMinMargin − ProfitSafetyBuffer)
//
// U is accounts.upstream_cost_multiplier (procurement cost), never rate_multiplier.
// D is the user's effective group multiplier (user override first, else the group
// default) multiplied once by the peak multiplier at pricing time.
//
// Both ProfitAdmits (runtime scheduling) and profit-preview must call
// ProfitAdmitsAccount so the two never diverge. The comparison keeps decimal
// precision; no intermediate Round(4) is applied.

// ProfitControlPlatformSupported reports whether profit control may be enabled
// for a group on this platform. Token platforms only; composite/unknown and
// media-only platforms are excluded.
func ProfitControlPlatformSupported(platform string) bool {
	if platform == PlatformComposite {
		return false
	}
	spec, ok := domain.LookupPlatform(platform)
	return ok && spec.Gateway != domain.PlatformGatewayNone
}

// ValidateProfitControlConfig checks the admin-supplied profit settings.
// margin and buffer must be finite, 0 <= x < 1, at most 5 decimal places, and
// margin+buffer < 1. A disabled config is accepted without further checks.
func ValidateProfitControlConfig(enabled bool, platform string, margin, buffer float64) error {
	if !enabled {
		return nil
	}
	if !ProfitControlPlatformSupported(platform) {
		return infraerrors.BadRequest("PROFIT_CONTROL_PLATFORM_UNSUPPORTED", "profit control is not available for this group platform")
	}
	if err := validateProfitFraction("profit_min_margin", margin); err != nil {
		return err
	}
	if err := validateProfitFraction("profit_safety_buffer", buffer); err != nil {
		return err
	}
	if margin+buffer >= 1 {
		return infraerrors.BadRequest("PROFIT_CONTROL_INVALID", "profit_min_margin + profit_safety_buffer must be less than 1")
	}
	return nil
}

func validateProfitFraction(name string, v float64) error {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v >= 1 {
		return infraerrors.BadRequest("PROFIT_CONTROL_INVALID", fmt.Sprintf("%s must be a finite number in [0, 1)", name))
	}
	d, err := decimal.NewFromString(strconv.FormatFloat(v, 'f', -1, 64))
	if err != nil || d.Exponent() < -5 {
		return infraerrors.BadRequest("PROFIT_CONTROL_INVALID", fmt.Sprintf("%s must have at most 5 decimal places", name))
	}
	return nil
}

// ProfitThreshold returns the maximum admissible U for a group, i.e.
// D × (1 − margin − buffer), computed in decimal from the stored values'
// shortest round-trip strings. ok is false when the threshold is not usable
// (non-finite input or a negative result), in which case nothing is admitted.
func ProfitThreshold(downstreamD, margin, buffer float64) (decimal.Decimal, bool) {
	if !finiteNonNegative(downstreamD) || !isFiniteFraction(margin) || !isFiniteFraction(buffer) {
		return decimal.Zero, false
	}
	d := decimalFromFloat(downstreamD)
	m := decimalFromFloat(margin)
	b := decimalFromFloat(buffer)
	factor := decimal.NewFromInt(1).Sub(m).Sub(b)
	if factor.IsNegative() {
		return decimal.Zero, false
	}
	return d.Mul(factor), true
}

// ProfitAdmitsAccount reports whether an account with procurement multiplier U
// may be scheduled under threshold. A nil U (not configured) and a negative U are
// rejected; U == 0 is a legal value and compares as 0. Equality admits.
// reason is empty when admitted, otherwise "invalid_account_cost" or "profit_threshold".
func ProfitAdmitsAccount(upstreamCost *decimal.Decimal, threshold decimal.Decimal) (admitted bool, reason string) {
	if upstreamCost == nil {
		return false, "invalid_account_cost"
	}
	if upstreamCost.IsNegative() {
		return false, "invalid_account_cost"
	}
	if upstreamCost.GreaterThan(threshold) {
		return false, "profit_threshold"
	}
	return true, ""
}

// ProfitAdmits is the shared decision used by runtime filtering and profit-preview.
func ProfitAdmits(upstreamCost *decimal.Decimal, downstreamD, margin, buffer float64) (bool, string) {
	threshold, ok := ProfitThreshold(downstreamD, margin, buffer)
	if !ok {
		return false, "profit_threshold"
	}
	return ProfitAdmitsAccount(upstreamCost, threshold)
}

// profitDownstreamMultiplier computes D for a group: the user's effective group
// multiplier (override already resolved by the caller) times the peak multiplier
// at pricingAt. It is a single product, never an override times the default.
func profitDownstreamMultiplier(effectiveGroupRate float64, group *Group, pricingAt time.Time) float64 {
	return effectiveGroupRate * group.PeakMultiplierAt(pricingAt)
}

func finiteNonNegative(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0
}

func isFiniteFraction(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v < 1
}

// decimalFromFloat converts a stored finite float to decimal using its shortest
// round-trip representation, so 0.0001 becomes exactly 0.0001 (not a binary
// approximation) and threshold arithmetic is not truncated.
func decimalFromFloat(v float64) decimal.Decimal {
	d, err := decimal.NewFromString(strconv.FormatFloat(v, 'f', -1, 64))
	if err != nil {
		return decimal.Zero
	}
	return d
}
