//go:build unit

package service

import (
	"math"
	"testing"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/stretchr/testify/require"
)

// TestGroupPeakRateMultiplier covers V09-AC15: a 14:00-18:00 window with multiplier 1.5.
// The test passes explicit instants, so it needs no clock and no sleeping.
func TestGroupPeakRateMultiplier(t *testing.T) {
	loc := timezone.Location()
	at := func(h, m int) time.Time {
		return time.Date(2026, 12, 13, h, m, 0, 0, loc)
	}
	const baseTokenMultiplier = 2.0

	peakGroup := &Group{PeakRateEnabled: true, PeakStart: "14:00", PeakEnd: "18:00", PeakRateMultiplier: 1.5}
	apiKey := &APIKey{Group: peakGroup}

	peakText, peakImage := peakAwareMultipliers(apiKey, baseTokenMultiplier, at(15, 0))
	offText, offImage := peakAwareMultipliers(apiKey, baseTokenMultiplier, at(19, 0))

	// Text tokens at 15:00 cost 1.5x the 19:00 cost. Image cost is identical.
	require.InDelta(t, 1.5, peakText/offText, 1e-9)
	require.InDelta(t, baseTokenMultiplier*1.5, peakText, 1e-9)
	require.InDelta(t, baseTokenMultiplier, offText, 1e-9)
	require.InDelta(t, offImage, peakImage, 1e-9)

	// Window is [start, end): 14:00 is inside, 18:00 and 13:59 are outside.
	require.InDelta(t, 1.5, peakGroup.PeakMultiplierAt(at(14, 0)), 1e-9)
	require.InDelta(t, 1.0, peakGroup.PeakMultiplierAt(at(18, 0)), 1e-9)
	require.InDelta(t, 1.0, peakGroup.PeakMultiplierAt(at(13, 59)), 1e-9)

	// Image pricing does not follow the peak factor, even with an independent image rate.
	indepGroup := &Group{
		PeakRateEnabled: true, PeakStart: "14:00", PeakEnd: "18:00", PeakRateMultiplier: 1.5,
		ImageRateIndependent: true, ImageRateMultiplier: 3.0,
	}
	indepKey := &APIKey{Group: indepGroup}
	_, indepPeakImage := peakAwareMultipliers(indepKey, baseTokenMultiplier, at(15, 0))
	_, indepOffImage := peakAwareMultipliers(indepKey, baseTokenMultiplier, at(19, 0))
	require.InDelta(t, 3.0, indepPeakImage, 1e-9)
	require.InDelta(t, indepOffImage, indepPeakImage, 1e-9)

	// Disabled or unset peak config leaves the multiplier at 1.
	disabled := &Group{PeakRateEnabled: false, PeakStart: "14:00", PeakEnd: "18:00", PeakRateMultiplier: 1.5}
	require.InDelta(t, 1.0, disabled.PeakMultiplierAt(at(15, 0)), 1e-9)
	require.InDelta(t, 1.0, (*Group)(nil).PeakMultiplierAt(at(15, 0)), 1e-9)
}

// TestGroupPeakRateValidation covers V09-AC16: invalid saves return 400.
func TestGroupPeakRateValidation(t *testing.T) {
	requireBadRequest := func(t *testing.T, err error) {
		t.Helper()
		require.Error(t, err)
		require.Equal(t, 400, infraerrors.Code(err))
	}

	// Reverse window 22:00-02:00 crosses midnight, which is not supported.
	requireBadRequest(t, ValidatePeakRateConfig(true, "22:00", "02:00", 1.5))
	// Equal start and end is an empty window.
	requireBadRequest(t, ValidatePeakRateConfig(true, "14:00", "14:00", 1.5))

	// Multiplier must be a finite number greater than zero. Zero is rejected.
	requireBadRequest(t, ValidatePeakRateConfig(true, "14:00", "18:00", 0))
	requireBadRequest(t, ValidatePeakRateConfig(true, "14:00", "18:00", -1))
	requireBadRequest(t, ValidatePeakRateConfig(true, "14:00", "18:00", math.NaN()))
	requireBadRequest(t, ValidatePeakRateConfig(true, "14:00", "18:00", math.Inf(1)))

	// Malformed HH:MM values.
	for _, bad := range []string{"", "9:00", "14-00", "24:00", "14:60", "14:0", "ab:cd", "14:00:00"} {
		requireBadRequest(t, ValidatePeakRateConfig(true, bad, "18:00", 1.5))
		requireBadRequest(t, ValidatePeakRateConfig(true, "14:00", bad, 1.5))
	}

	// Valid enabled config and any disabled config pass.
	require.NoError(t, ValidatePeakRateConfig(true, "14:00", "18:00", 1.5))
	require.NoError(t, ValidatePeakRateConfig(true, "00:00", "23:59", 0.5))
	require.NoError(t, ValidatePeakRateConfig(false, "bogus", "", 0))
}
