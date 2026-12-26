//go:build unit

package service

import (
	"math"
	"testing"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

func u(v string) *decimal.Decimal {
	d, err := decimal.NewFromString(v)
	if err != nil {
		panic(err)
	}
	return &d
}

// TestProfitControlReadsUpstreamCost covers V09-AC18: admission reads
// upstream_cost_multiplier, not rate_multiplier. D=1, margin=0.3, buffer=0 gives
// threshold 0.7. U=0.6 admits; U=0.8 is vetoed even if rate_multiplier is lower.
func TestProfitControlReadsUpstreamCost(t *testing.T) {
	const d, margin, buffer = 1.0, 0.3, 0.0

	admitted, reason := ProfitAdmits(u("0.6"), d, margin, buffer)
	require.True(t, admitted, "U=0.6 must be admitted (0.6 <= 0.7)")
	require.Empty(t, reason)

	admitted, reason = ProfitAdmits(u("0.8"), d, margin, buffer)
	require.False(t, admitted, "U=0.8 must be vetoed (0.8 > 0.7)")
	require.Equal(t, "profit_threshold", reason)
}

// TestProfitControlRejectsNullCost covers V09-AC19: a nil upstream_cost_multiplier
// is vetoed as invalid_account_cost, never defaulted to 1.
func TestProfitControlRejectsNullCost(t *testing.T) {
	admitted, reason := ProfitAdmits(nil, 1.0, 0.3, 0.0)
	require.False(t, admitted)
	require.Equal(t, "invalid_account_cost", reason)

	negative := decimal.NewFromInt(-1)
	admitted, reason = ProfitAdmits(&negative, 1.0, 0.3, 0.0)
	require.False(t, admitted)
	require.Equal(t, "invalid_account_cost", reason)

	zero := decimal.Zero
	admitted, _ = ProfitAdmits(&zero, 1.0, 0.3, 0.0)
	require.True(t, admitted, "U=0 is a legal value and must be admitted")
}

// TestProfitControlEqualityAdmits covers V09-AC20: U exactly equal to the
// threshold is admitted. U=0.7000 with threshold 0.7 admits; U=0.7001 is vetoed.
func TestProfitControlEqualityAdmits(t *testing.T) {
	admitted, _ := ProfitAdmits(u("0.7000"), 1.0, 0.3, 0.0)
	require.True(t, admitted, "U equal to the threshold must be admitted")

	admitted, reason := ProfitAdmits(u("0.7001"), 1.0, 0.3, 0.0)
	require.False(t, admitted)
	require.Equal(t, "profit_threshold", reason)
}

// TestProfitControlUsesPeakMultiplier covers V09-AC25: the peak multiplier is
// part of D. Group rate 1.0, margin 0.3, buffer 0, peak multiplier 1.5. Inside the
// peak window D=1.5 and threshold=1.05, so U=1.0 is admitted; outside D=1 and
// threshold=0.7, so U=1.0 is vetoed.
func TestProfitControlUsesPeakMultiplier(t *testing.T) {
	loc := timezone.Location()
	at := func(h, m int) time.Time {
		return time.Date(2026, 12, 13, h, m, 0, 0, loc)
	}
	group := &Group{RateMultiplier: 1, ProfitMinMargin: 0.3, PeakRateEnabled: true, PeakStart: "14:00", PeakEnd: "18:00", PeakRateMultiplier: 1.5}

	inside := profitDownstreamMultiplier(group.RateMultiplier, group, at(15, 0))
	require.InDelta(t, 1.5, inside, 1e-9)
	admitted, _ := ProfitAdmits(u("1.0"), inside, group.ProfitMinMargin, group.ProfitSafetyBuffer)
	require.True(t, admitted, "inside the peak window U=1.0 <= 1.05 must be admitted")

	outside := profitDownstreamMultiplier(group.RateMultiplier, group, at(19, 0))
	require.InDelta(t, 1.0, outside, 1e-9)
	admitted, reason := ProfitAdmits(u("1.0"), outside, group.ProfitMinMargin, group.ProfitSafetyBuffer)
	require.False(t, admitted, "outside the peak window U=1.0 > 0.7 must be vetoed")
	require.Equal(t, "profit_threshold", reason)
}

// TestProfitControlPrecisionBoundary covers the precision half of V09-AC233:
// U=0.0001, D=1, buffer=0. margin=0.99999 must veto; margin=0.9999 must admit at
// equality. The threshold is not rounded to 4 decimals first.
func TestProfitControlPrecisionBoundary(t *testing.T) {
	admitted, reason := ProfitAdmits(u("0.0001"), 1.0, 0.99999, 0.0)
	require.False(t, admitted, "margin 0.99999 gives threshold 0.00001, U=0.0001 must be vetoed")
	require.Equal(t, "profit_threshold", reason)

	admitted, _ = ProfitAdmits(u("0.0001"), 1.0, 0.9999, 0.0)
	require.True(t, admitted, "margin 0.9999 gives threshold 0.0001, equality must admit")
}

// TestProfitControlRejectsComposite covers V09-AC23: profit control cannot be
// enabled on a composite (aggregate) group or on a non-token platform.
func TestProfitControlRejectsComposite(t *testing.T) {
	require.False(t, ProfitControlPlatformSupported(PlatformComposite))

	err := ValidateProfitControlConfig(true, PlatformComposite, 0.3, 0.0)
	require.Error(t, err)
	var appErr *infraerrors.ApplicationError
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, int32(400), appErr.Code)

	err = ValidateProfitControlConfig(true, PlatformSeedace, 0.3, 0.0)
	require.Error(t, err, "media-only platforms must not enable profit control")

	require.NoError(t, ValidateProfitControlConfig(true, PlatformOpenAI, 0.3, 0.0))
	require.NoError(t, ValidateProfitControlConfig(true, PlatformAnthropic, 0.3, 0.0))
	require.NoError(t, ValidateProfitControlConfig(true, PlatformKimi, 0.3, 0.0))
	require.NoError(t, ValidateProfitControlConfig(false, PlatformComposite, 0.3, 0.0), "a disabled config is accepted")
}

// TestProfitControlRejectsInvalidParameters covers the validation half of
// V09-AC233: margin=1, margin+buffer=1, more than 5 decimal places, and
// non-finite values are all rejected with 400.
func TestProfitControlRejectsInvalidParameters(t *testing.T) {
	cases := []struct {
		name           string
		margin, buffer float64
	}{
		{"margin equals 1", 1.0, 0.0},
		{"margin plus buffer equals 1", 0.5, 0.5},
		{"more than 5 decimal places", 0.000001, 0.0},
		{"negative margin", -0.1, 0.0},
		{"NaN", math.NaN(), 0.0},
		{"positive infinity", math.Inf(1), 0.0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateProfitControlConfig(true, PlatformOpenAI, tc.margin, tc.buffer)
			require.Error(t, err)
			var appErr *infraerrors.ApplicationError
			require.ErrorAs(t, err, &appErr)
			require.Equal(t, int32(400), appErr.Code)
		})
	}
}
