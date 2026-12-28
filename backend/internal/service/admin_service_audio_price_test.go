//go:build unit

package service

import (
	"context"
	"math"
	"testing"

	"github.com/stretchr/testify/require"
)

type audioPriceServiceGroupRepoStub struct {
	GroupRepository
	stored  *Group
	created *Group
	updated *Group
}

func (s *audioPriceServiceGroupRepoStub) Create(_ context.Context, g *Group) error {
	cp := *g
	s.created = &cp
	s.stored = &cp
	return nil
}

func (s *audioPriceServiceGroupRepoStub) GetByID(_ context.Context, _ int64) (*Group, error) {
	cp := *s.stored
	cp.AudioRealtimePricePerMin = cloneAudioPrice(s.stored.AudioRealtimePricePerMin)
	cp.AudioTTSPricePerMillionChars = cloneAudioPrice(s.stored.AudioTTSPricePerMillionChars)
	cp.AudioSTTPricePerHour = cloneAudioPrice(s.stored.AudioSTTPricePerHour)
	return &cp, nil
}

func (s *audioPriceServiceGroupRepoStub) Update(_ context.Context, g *Group) error {
	cp := *g
	cp.AudioRealtimePricePerMin = cloneAudioPrice(g.AudioRealtimePricePerMin)
	cp.AudioTTSPricePerMillionChars = cloneAudioPrice(g.AudioTTSPricePerMillionChars)
	cp.AudioSTTPricePerHour = cloneAudioPrice(g.AudioSTTPricePerHour)
	s.updated = &cp
	s.stored = &cp
	return nil
}

func TestAdminServiceAudioPriceTriStateAndValidation(t *testing.T) {
	ctx := context.Background()
	zero := 0.0
	posRT, posTTS, posSTT := 0.08, 15.5, 0.25

	repo := &audioPriceServiceGroupRepoStub{
		stored: &Group{
			ID:                           1,
			Name:                         "grok-voice",
			Platform:                     PlatformGrok,
			Status:                       StatusActive,
			RateMultiplier:               1,
			AudioRealtimePricePerMin:     &posRT,
			AudioTTSPricePerMillionChars: &zero,
			AudioSTTPricePerHour:         nil,
		},
	}
	svc := NewAdminService(nil, repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	// 1. Omitted (Provided=false, nil) preserves all existing values (positive, zero, nil).
	updated, err := svc.UpdateGroup(ctx, 1, &UpdateGroupInput{})
	require.NoError(t, err)
	require.NotNil(t, updated.AudioRealtimePricePerMin)
	require.Equal(t, posRT, *updated.AudioRealtimePricePerMin)
	require.NotNil(t, updated.AudioTTSPricePerMillionChars)
	require.Equal(t, 0.0, *updated.AudioTTSPricePerMillionChars)
	require.Nil(t, updated.AudioSTTPricePerHour)

	// 2. Positive -> nil, zero -> nil, nil -> 0 in a single update.
	updated, err = svc.UpdateGroup(ctx, 1, &UpdateGroupInput{
		AudioRealtimePricePerMin:             nil,
		AudioRealtimePricePerMinProvided:     true,
		AudioTTSPricePerMillionChars:         nil,
		AudioTTSPricePerMillionCharsProvided: true,
		AudioSTTPricePerHour:                 &zero,
		AudioSTTPricePerHourProvided:         true,
	})
	require.NoError(t, err)
	require.Nil(t, updated.AudioRealtimePricePerMin)
	require.Nil(t, updated.AudioTTSPricePerMillionChars)
	require.NotNil(t, updated.AudioSTTPricePerHour)
	require.Equal(t, 0.0, *updated.AudioSTTPricePerHour)

	// 3. Direct service calls reject negative, NaN, Inf, >12 integer digits, >8 fractional digits.
	invalidValues := []float64{-0.01, -1, math.NaN(), math.Inf(1), math.Inf(-1), 1e12, 0.000000001}
	for _, bad := range invalidValues {
		v := bad
		_, err = svc.UpdateGroup(ctx, 1, &UpdateGroupInput{
			AudioRealtimePricePerMin:         &v,
			AudioRealtimePricePerMinProvided: true,
		})
		require.Error(t, err, "update realtime=%v", bad)

		_, err = svc.UpdateGroup(ctx, 1, &UpdateGroupInput{
			AudioTTSPricePerMillionChars:         &v,
			AudioTTSPricePerMillionCharsProvided: true,
		})
		require.Error(t, err, "update tts=%v", bad)

		_, err = svc.UpdateGroup(ctx, 1, &UpdateGroupInput{
			AudioSTTPricePerHour:         &v,
			AudioSTTPricePerHourProvided: true,
		})
		require.Error(t, err, "update stt=%v", bad)

		_, err = svc.CreateGroup(ctx, &CreateGroupInput{
			Name:                     "bad",
			Platform:                 PlatformGrok,
			RateMultiplier:           1,
			AudioRealtimePricePerMin: &v,
		})
		require.Error(t, err, "create realtime=%v", bad)
	}

	// 4. CreateGroup with explicit zero & positive stores independent clones (normalizing -0.0).
	negZero := math.Copysign(0, -1)
	created, err := svc.CreateGroup(ctx, &CreateGroupInput{
		Name:                         "grok-voice-2",
		Platform:                     PlatformGrok,
		RateMultiplier:               1,
		AudioRealtimePricePerMin:     &negZero,
		AudioTTSPricePerMillionChars: &posTTS,
		AudioSTTPricePerHour:         &posSTT,
	})
	require.NoError(t, err)
	require.NotNil(t, created.AudioRealtimePricePerMin)
	require.Equal(t, 0.0, *created.AudioRealtimePricePerMin)
	require.False(t, math.Signbit(*created.AudioRealtimePricePerMin))
	require.Equal(t, posTTS, *created.AudioTTSPricePerMillionChars)
	require.Equal(t, posSTT, *created.AudioSTTPricePerHour)
}
