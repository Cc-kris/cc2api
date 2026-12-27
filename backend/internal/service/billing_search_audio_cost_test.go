//go:build unit

package service

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCalculateAudioCost(t *testing.T) {
	t.Parallel()
	s := &BillingService{}

	rt, tts, stt := 0.10, 15.0, 0.50
	cfg := &audioPriceConfig{RealtimePerMin: &rt, TTSPerMChars: &tts, STTPerHour: &stt}

	require.InDelta(t, 0.20, s.CalculateAudioCost("realtime", 2, cfg, 1).ActualCost, 1e-9)
	require.InDelta(t, 0.30, s.CalculateAudioCost("realtime", 2, cfg, 1.5).ActualCost, 1e-9)
	require.InDelta(t, 0.20, s.CalculateAudioCost("realtime", 2, cfg, 1.5).TotalCost, 1e-9)
	require.Equal(t, string(BillingModePerRequest), s.CalculateAudioCost("realtime", 2, cfg, 1.5).BillingMode)
	require.InDelta(t, 1.5, s.CalculateAudioCost("tts", 0.1, cfg, 1).ActualCost, 1e-9)
	require.InDelta(t, 0.25, s.CalculateAudioCost("stt", 0.5, cfg, 1).ActualCost, 1e-9)
	require.Equal(t, 0.0, s.CalculateAudioCost("unknown", 1, cfg, 1).ActualCost)

	// nil config -> official defaults ($0.05/min, $15/M chars, $0.10/hr)
	require.InDelta(t, 0.05, s.CalculateAudioCost("realtime", 1, nil, 1).ActualCost, 1e-9)
	require.InDelta(t, 15.0, s.CalculateAudioCost("tts", 1, nil, 1).ActualCost, 1e-9)
	require.InDelta(t, 0.10, s.CalculateAudioCost("stt", 1, nil, 1).ActualCost, 1e-9)

	// explicit 0 -> free; nil fields in same config still fall back to defaults
	zero := 0.0
	partial := &audioPriceConfig{RealtimePerMin: &zero}
	require.Equal(t, 0.0, s.CalculateAudioCost("realtime", 5, partial, 2).ActualCost)
	require.Equal(t, 0.0, s.CalculateAudioCost("realtime", 5, partial, 2).TotalCost)
	require.InDelta(t, 15.0, s.CalculateAudioCost("tts", 1, partial, 1).ActualCost, 1e-9)
	require.InDelta(t, 0.10, s.CalculateAudioCost("stt", 1, partial, 1).ActualCost, 1e-9)

	// explicit 0 for tts and stt
	require.Equal(t, 0.0, s.CalculateAudioCost("tts", 1, &audioPriceConfig{TTSPerMChars: &zero}, 1).ActualCost)
	require.Equal(t, 0.0, s.CalculateAudioCost("stt", 1, &audioPriceConfig{STTPerHour: &zero}, 1).ActualCost)

	// boundary cases: zero/negative/NaN duration, negative multiplier
	require.Equal(t, 0.0, s.CalculateAudioCost("realtime", 0, cfg, 1).ActualCost)
	require.Equal(t, 0.0, s.CalculateAudioCost("realtime", -1, cfg, 1).ActualCost)
	require.Equal(t, 0.0, s.CalculateAudioCost("realtime", math.NaN(), cfg, 1).ActualCost)
	require.Equal(t, 0.0, s.CalculateAudioCost("realtime", math.Inf(1), cfg, 1).ActualCost)
	require.Equal(t, 0.0, s.CalculateAudioCost("realtime", 2, cfg, -1).ActualCost)
}

func TestGroupAudioPriceConfigFromAPIKey(t *testing.T) {
	t.Parallel()
	require.Nil(t, groupAudioPriceConfigFromAPIKey(nil))
	require.Nil(t, groupAudioPriceConfigFromAPIKey(&APIKey{}))

	rt, tts, stt := 0.08, 0.0, 0.25
	cfg := groupAudioPriceConfigFromAPIKey(&APIKey{
		Group: &Group{
			AudioRealtimePricePerMin:     &rt,
			AudioTTSPricePerMillionChars: &tts,
			AudioSTTPricePerHour:         &stt,
		},
	})
	require.NotNil(t, cfg)
	require.Equal(t, 0.08, *cfg.RealtimePerMin)
	require.Equal(t, 0.0, *cfg.TTSPerMChars)
	require.Equal(t, 0.25, *cfg.STTPerHour)
}
