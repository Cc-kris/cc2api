//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/stretchr/testify/require"
)

// TestProfitGatePricesEachTurnAtItsOwnStart covers V09-AC218 (per-turn record time):
// a WebSocket turn that starts inside the peak window gets D=1.5, and a later turn
// that starts outside it gets D=1. The gate is built from the turn's start time, not
// from the connection time or the selection clock.
func TestProfitGatePricesEachTurnAtItsOwnStart(t *testing.T) {
	loc := timezone.Location()
	group := &Group{
		ID:                   3,
		Platform:             PlatformAnthropic,
		RateMultiplier:       1,
		ProfitControlEnabled: true,
		ProfitMinMargin:      0.3,
		PeakRateEnabled:      true,
		PeakStart:            "14:00",
		PeakEnd:              "18:00",
		PeakRateMultiplier:   1.5,
	}
	turnAt := func(h, m int) context.Context {
		return context.WithValue(context.Background(), channelPricingStartKey{}, time.Date(2026, 12, 13, h, m, 0, 0, loc))
	}

	peak := profitGateFromContext(withProfitGate(turnAt(15, 0), group, nil, profitGatePricingAt(turnAt(15, 0))))
	require.NotNil(t, peak)
	require.InDelta(t, 1.5, peak.downstreamD, 1e-9)
	admitted, _ := ProfitAdmits(u("1.0"), peak.downstreamD, peak.margin, peak.buffer)
	require.True(t, admitted, "peak turn: U=1.0 <= 1.05 is admitted")

	offPeak := profitGateFromContext(withProfitGate(turnAt(19, 0), group, nil, profitGatePricingAt(turnAt(19, 0))))
	require.NotNil(t, offPeak)
	require.InDelta(t, 1.0, offPeak.downstreamD, 1e-9)
	admitted, reason := ProfitAdmits(u("1.0"), offPeak.downstreamD, offPeak.margin, offPeak.buffer)
	require.False(t, admitted, "off-peak turn: U=1.0 > 0.7 is vetoed")
	require.Equal(t, "profit_threshold", reason)
}

// TestProfitGatePricingFallsBackToClock checks that a request without a turn start
// time still gets a usable instant, so non-WebSocket paths are unchanged.
func TestProfitGatePricingFallsBackToClock(t *testing.T) {
	before := time.Now()
	at := profitGatePricingAt(context.Background())
	require.False(t, at.Before(before))
	require.False(t, at.After(time.Now()))
}
