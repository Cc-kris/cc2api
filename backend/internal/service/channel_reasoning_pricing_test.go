//go:build unit

package service

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// V09-R10: group/channel reasoning-effort multiplier validation. Every rejection
// must surface as HTTP 400 with code INVALID_REASONING_EFFORT_MULTIPLIER.

func requireInvalidReasoningEffortMultiplier(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)
	require.Contains(t, err.Error(), reasoningEffortMultiplierErrorCode)
}

func TestReasoningEffortMultiplierValidation_ChannelAcceptsSupportedKeys(t *testing.T) {
	for _, key := range allowedReasoningEffortMultiplierKeys {
		require.NoError(t, ValidateReasoningEffortMultipliers(map[string]float64{key: 1.5}), key)
	}
	require.NoError(t, ValidateReasoningEffortMultipliers(nil), "empty map means not configured")
	require.NoError(t, ValidateReasoningEffortMultipliers(map[string]float64{}))
}

func TestReasoningEffortMultiplierValidation_ChannelRejectsBadValues(t *testing.T) {
	cases := map[string]map[string]float64{
		"unknown key":       {"extreme": 1.5},
		"key is upper case": {"High": 1.5},
		"key is blank":      {"": 1.5},
		"zero":              {"high": 0},
		"negative":          {"high": -1},
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			requireInvalidReasoningEffortMultiplier(t, ValidateReasoningEffortMultipliers(input))
		})
	}
}

func TestReasoningEffortMultiplierValidation_GroupAcceptsDecimalStrings(t *testing.T) {
	for _, value := range []string{"2", "1.5", "0.75", ".5", "1.", " 1.25 ", "999999.999999"} {
		require.NoError(t, ValidateReasoningEffortMultipliersDecimal(map[string]string{"high": value}), value)
	}
}

func TestReasoningEffortMultiplierValidation_GroupRejectsBadValues(t *testing.T) {
	cases := map[string]string{
		"unknown key": "extreme",
		"empty":       "",
		"blank":       "   ",
		"zero":        "0",
		"zero padded": "0.0",
		"negative":    "-1",
		"sign":        "+1",
		"exponent":    "1e3",
		"hex":         "0x10",
		"NaN":         "NaN",
		"Inf":         "Inf",
		"Infinity":    "Infinity",
		"fraction":    "1/2",
		"text":        "two",
	}
	for name, value := range cases {
		t.Run(name, func(t *testing.T) {
			input := map[string]string{"high": value}
			if name == "unknown key" {
				input = map[string]string{"extreme": "1.5"}
			}
			requireInvalidReasoningEffortMultiplier(t, ValidateReasoningEffortMultipliersDecimal(input))
		})
	}
}

func TestReasoningEffortMultiplierValidation_GroupOverflowRejected(t *testing.T) {
	// 1 followed by 400 zeros overflows float64; big.Rat parses it, Float64 returns ±Inf.
	huge := "1" + strings.Repeat("0", 400)
	requireInvalidReasoningEffortMultiplier(t,
		ValidateReasoningEffortMultipliersDecimal(map[string]string{"max": huge}),
	)
}

func TestReasoningEffortMultiplierValidation_ChannelServiceRejectsInvalidPricing(t *testing.T) {
	requireInvalidReasoningEffortMultiplier(t, validatePricingEntries([]ChannelModelPricing{{
		Models:                     []string{"claude-fable-5-1"},
		BillingMode:                BillingModeToken,
		InputPrice:                 ptrFloat(1e-6),
		ReasoningEffortMultipliers: map[string]float64{"ultra": 2},
	}}))
}

func TestReasoningEffortMultiplierValidation_GroupModelPricingRejectsInvalidEntry(t *testing.T) {
	err := ValidateModelPricing(map[string]GroupModelPricing{
		"claude-fable-5-1": {ReasoningEffortMultipliers: map[string]string{"high": "-2"}},
	})
	requireInvalidReasoningEffortMultiplier(t, err)
}
