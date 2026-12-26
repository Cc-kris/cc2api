package service

import (
	"fmt"
	"math"
	"math/big"
	"net/http"
	"regexp"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// Reasoning-effort billing multipliers (V09-R10).
//
// Precedence for one token-billed request, using the FINAL forwarded effort:
//  1. the group's per-model pricing entry defines that effort -> group value;
//  2. otherwise the channel's model pricing defines it -> channel value;
//  3. otherwise 1.
//
// The two sources are never multiplied together. The chosen value is applied
// once to token billing (CostBreakdown.ActualCost). Image, video and
// per-request billing never use it.

const reasoningEffortMultiplierErrorCode = "INVALID_REASONING_EFFORT_MULTIPLIER"

// allowedReasoningEffortMultiplierKeys are the only effort keys this version accepts.
var allowedReasoningEffortMultiplierKeys = []string{"low", "medium", "high", "xhigh", "max"}

// decimalMultiplierPattern accepts plain unsigned decimals such as "2", "1.5", ".5".
// It rejects signs, exponents, hex, "NaN", "Inf" and fractions like "1/2".
var decimalMultiplierPattern = regexp.MustCompile(`^(?:\d+\.?\d*|\.\d+)$`)

func isAllowedReasoningEffortMultiplierKey(key string) bool {
	for _, allowed := range allowedReasoningEffortMultiplierKeys {
		if key == allowed {
			return true
		}
	}
	return false
}

// normalizeReasoningEffortKey maps a forwarded effort to its lookup key.
func normalizeReasoningEffortKey(effort string) string {
	return strings.ToLower(strings.TrimSpace(effort))
}

func reasoningEffortMultiplierError(format string, args ...any) error {
	return infraerrors.New(http.StatusBadRequest, reasoningEffortMultiplierErrorCode, fmt.Sprintf(format, args...))
}

// parseReasoningEffortMultiplierDecimal parses a decimal string into a finite positive float64.
// The exact value is checked with big.Rat, so overflowing or zero inputs are rejected.
func parseReasoningEffortMultiplierDecimal(value string) (float64, bool) {
	trimmed := strings.TrimSpace(value)
	if !decimalMultiplierPattern.MatchString(trimmed) {
		return 0, false
	}
	rat, ok := new(big.Rat).SetString(trimmed)
	if !ok || rat.Sign() <= 0 {
		return 0, false
	}
	f, _ := rat.Float64()
	if math.IsInf(f, 0) || math.IsNaN(f) || f <= 0 {
		return 0, false
	}
	return f, true
}

// ValidateReasoningEffortMultipliersDecimal validates a group per-model map whose values are decimal strings.
// Unknown keys, empty or non-numeric values, zero, negatives, NaN and Infinity are rejected with
// INVALID_REASONING_EFFORT_MULTIPLIER (HTTP 400). An empty map means "not configured".
func ValidateReasoningEffortMultipliersDecimal(multipliers map[string]string) error {
	for key, value := range multipliers {
		if !isAllowedReasoningEffortMultiplierKey(key) {
			return reasoningEffortMultiplierError("unsupported reasoning effort multiplier key %q", key)
		}
		if _, ok := parseReasoningEffortMultiplierDecimal(value); !ok {
			return reasoningEffortMultiplierError("reasoning effort multiplier %q must be a finite positive decimal", key)
		}
	}
	return nil
}

// ValidateReasoningEffortMultipliers validates a channel map whose values are JSON numbers.
func ValidateReasoningEffortMultipliers(multipliers map[string]float64) error {
	for key, value := range multipliers {
		if !isAllowedReasoningEffortMultiplierKey(key) {
			return reasoningEffortMultiplierError("unsupported reasoning effort multiplier key %q", key)
		}
		if !isFinitePositive(value) {
			return reasoningEffortMultiplierError("reasoning effort multiplier %q must be a finite positive number", key)
		}
	}
	return nil
}

// parseReasoningEffortMultipliers converts a validated group map to float multipliers.
// Invalid entries are skipped; callers validate on write, so this only guards reads.
func parseReasoningEffortMultipliers(multipliers map[string]string) map[string]float64 {
	if len(multipliers) == 0 {
		return nil
	}
	out := make(map[string]float64, len(multipliers))
	for key, value := range multipliers {
		if !isAllowedReasoningEffortMultiplierKey(key) {
			continue
		}
		if f, ok := parseReasoningEffortMultiplierDecimal(value); ok {
			out[key] = f
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// groupReasoningEffortMultipliersForModel returns the parsed effort multipliers of a group's
// per-model pricing entry. The model match is case-insensitive, as in applyGroupOverrides.
func groupReasoningEffortMultipliersForModel(group *Group, model string) map[string]float64 {
	if group == nil {
		return nil
	}
	gp, ok := group.ModelPricing[model]
	if !ok {
		for name, p := range group.ModelPricing {
			if strings.EqualFold(name, model) {
				gp, ok = p, true
				break
			}
		}
	}
	if !ok {
		return nil
	}
	return parseReasoningEffortMultipliers(gp.ReasoningEffortMultipliers)
}

// reasoningEffortSource reports which source supplies the multiplier for an effort key:
// "group", "channel", or "" when neither configures it.
func (r *ResolvedPricing) reasoningEffortSource(key string) string {
	if r == nil {
		return ""
	}
	if _, ok := r.GroupReasoningEffortMultipliers[key]; ok {
		return "group"
	}
	if _, ok := r.ChannelReasoningEffortMultipliers[key]; ok {
		return "channel"
	}
	return ""
}

// modelSquareReasoningEffortMultipliers returns the winning multiplier for each configured effort.
// Efforts with no configured source are omitted, so the public payload stays empty by default.
func modelSquareReasoningEffortMultipliers(r *ResolvedPricing) map[string]float64 {
	var out map[string]float64
	for _, key := range allowedReasoningEffortMultiplierKeys {
		if r.reasoningEffortSource(key) == "" {
			continue
		}
		if out == nil {
			out = make(map[string]float64, len(allowedReasoningEffortMultiplierKeys))
		}
		out[key] = r.ReasoningEffortMultiplier(key)
	}
	return out
}

// modelSquareReasoningEffortSources maps each effort in modelSquareReasoningEffortMultipliers to "group" or "channel".
func modelSquareReasoningEffortSources(r *ResolvedPricing) map[string]string {
	var out map[string]string
	for _, key := range allowedReasoningEffortMultiplierKeys {
		source := r.reasoningEffortSource(key)
		if source == "" {
			continue
		}
		if out == nil {
			out = make(map[string]string, len(allowedReasoningEffortMultiplierKeys))
		}
		out[key] = source
	}
	return out
}

// ReasoningEffortMultiplier returns the single effective multiplier for the forwarded effort.
// Group entry first, then channel entry, then 1. Group and channel values are never multiplied.
func (r *ResolvedPricing) ReasoningEffortMultiplier(effort string) float64 {
	if r == nil {
		return 1
	}
	key := normalizeReasoningEffortKey(effort)
	if key == "" {
		return 1
	}
	if m, ok := r.GroupReasoningEffortMultipliers[key]; ok {
		return m
	}
	if m, ok := r.ChannelReasoningEffortMultipliers[key]; ok {
		return m
	}
	return 1
}
