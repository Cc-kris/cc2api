//go:build unit

package service

import (
	"context"
	"math"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

func float64PtrForTest(v float64) *float64 { return &v }

func TestOpenAISchedulerOAuthRateMultiplierDefaultsAndExplicitZero(t *testing.T) {
	require.Equal(t, float64PtrForTest(1.0), parseOpenAISchedulerSettings(map[string]string{}).OAuthSchedulingRateMultiplier)
	require.Equal(t, float64PtrForTest(0.0), parseOpenAISchedulerSettings(map[string]string{openAIOAuthSchedulingRateMultiplierSettingKey: "0"}).OAuthSchedulingRateMultiplier)
	require.Equal(t, float64PtrForTest(0.25), parseOpenAISchedulerSettings(map[string]string{openAIOAuthSchedulingRateMultiplierSettingKey: "0.25"}).OAuthSchedulingRateMultiplier)
	for _, raw := range []string{"", "  ", "-1", "NaN", "Inf", "abc"} {
		require.Nil(t, parseOpenAISchedulerSettings(map[string]string{openAIOAuthSchedulingRateMultiplierSettingKey: raw}).OAuthSchedulingRateMultiplier, raw)
	}
}

func TestOpenAISchedulerSettingValuesNumericAndBoolFields(t *testing.T) {
	values, err := OpenAISchedulerSettings{
		LowUpstreamRatePriorityEnabled: true,
		OAuthSchedulingRateMultiplier:  float64PtrForTest(0.05),
		Priority:                       "1",
		UpstreamCost:                   "0.2",
	}.settingValues()
	require.NoError(t, err)
	require.Equal(t, "true", values["openai_low_upstream_rate_priority_enabled"])
	require.Equal(t, "0.05", values[openAIOAuthSchedulingRateMultiplierSettingKey])
	require.Equal(t, "0.2", values["openai_advanced_scheduler_weight_upstream_cost"])

	cleared, err := OpenAISchedulerSettings{Priority: "1"}.settingValues()
	require.NoError(t, err)
	require.Equal(t, "", cleared[openAIOAuthSchedulingRateMultiplierSettingKey])
}

func TestOpenAISchedulerSettingValuesRejectsInvalidOAuthAndUpstreamCost(t *testing.T) {
	for _, m := range []float64{-0.1, math.NaN(), math.Inf(1)} {
		rate := m
		_, err := OpenAISchedulerSettings{Priority: "1", OAuthSchedulingRateMultiplier: &rate}.settingValues()
		require.Error(t, err)
	}
	for _, raw := range []string{"-1", "abc", "NaN"} {
		_, err := OpenAISchedulerSettings{UpstreamCost: raw}.settingValues()
		require.Error(t, err, raw)
	}
}

func TestOpenAISchedulerSettingValuesRejectsAllZeroBaseWeights(t *testing.T) {
	_, err := OpenAISchedulerSettings{Priority: "0", Load: "0", Queue: "0", ErrorRate: "0", TTFT: "0", Reset: "0", UpstreamCost: "0"}.settingValues()
	require.Error(t, err)
	_, err = OpenAISchedulerSettings{Priority: "0", Load: "0", Queue: "0", ErrorRate: "0", TTFT: "0", Reset: "0", UpstreamCost: "0.1"}.settingValues()
	require.Error(t, err)
}

func TestOpenAISchedulerSettingsUpdateMergeKeepsOmittedAndAppliesExplicitZero(t *testing.T) {
	previous := OpenAISchedulerSettings{LowUpstreamRatePriorityEnabled: true, OAuthSchedulingRateMultiplier: float64PtrForTest(0.5), UpstreamCost: "0.3"}
	zero := 0.0
	merged := OpenAISchedulerSettingsUpdate{OAuthSchedulingRateMultiplier: &zero}.Merge(previous)
	require.Equal(t, float64PtrForTest(0.0), merged.OAuthSchedulingRateMultiplier)
	require.True(t, merged.LowUpstreamRatePriorityEnabled)
	require.Equal(t, "0.3", merged.UpstreamCost)

	kept := OpenAISchedulerSettingsUpdate{}.Merge(previous)
	require.Equal(t, float64PtrForTest(0.5), kept.OAuthSchedulingRateMultiplier)

	clearedPrev := OpenAISchedulerSettings{OAuthSchedulingRateMultiplier: nil}
	require.Nil(t, OpenAISchedulerSettingsUpdate{}.Merge(clearedPrev).OAuthSchedulingRateMultiplier)
}

func TestSchedulerControlsDefaultsWithoutOwnerOrRepo(t *testing.T) {
	var nilGateway *OpenAIGatewayService
	require.Equal(t, float64PtrForTest(1.0), nilGateway.schedulerControls(context.Background()).OAuthSchedulingRateMultiplier)

	gateway := &OpenAIGatewayService{rateLimitService: &RateLimitService{settingService: &SettingService{}}}
	require.Equal(t, float64PtrForTest(1.0), gateway.schedulerControls(context.Background()).OAuthSchedulingRateMultiplier)
}

func TestSettingServiceUpdateWritesLowRateOAuthAndUpstreamCost(t *testing.T) {
	repo := &settingUpdateRepoStub{values: map[string]string{}}
	svc := NewSettingService(repo, &config.Config{})
	require.NoError(t, svc.UpdateSettings(context.Background(), &SystemSettings{
		OpenAISchedulerSettings: OpenAISchedulerSettings{LowUpstreamRatePriorityEnabled: true, OAuthSchedulingRateMultiplier: float64PtrForTest(0), UpstreamCost: "0.2"},
	}))
	require.Equal(t, "true", repo.updates["openai_low_upstream_rate_priority_enabled"])
	require.Equal(t, "0", repo.updates[openAIOAuthSchedulingRateMultiplierSettingKey])
	require.Equal(t, "0.2", repo.updates["openai_advanced_scheduler_weight_upstream_cost"])
}

func TestParseSettingsExposesEffectiveUpstreamCostWeight(t *testing.T) {
	cfg := &config.Config{}
	cfg.Gateway.OpenAIWS.SchedulerScoreWeights.UpstreamCost = 0.4
	svc := NewSettingService(&settingUpdateRepoStub{values: map[string]string{}}, cfg)
	require.Equal(t, "0.4", svc.parseSettings(map[string]string{}).OpenAIAdvancedSchedulerEffectiveWeightUpstreamCost)
	require.Equal(t, "0.2", svc.parseSettings(map[string]string{"openai_advanced_scheduler_weight_upstream_cost": "0.2"}).OpenAIAdvancedSchedulerEffectiveWeightUpstreamCost)
	// An invalid override inherits the YAML value.
	require.Equal(t, "0.4", svc.parseSettings(map[string]string{"openai_advanced_scheduler_weight_upstream_cost": "bad"}).OpenAIAdvancedSchedulerEffectiveWeightUpstreamCost)
}

func TestUpdateSettingsRejectsEffectiveAllZeroWeights(t *testing.T) {
	repo := &settingUpdateRepoStub{values: map[string]string{}}
	svc := NewSettingService(repo, &config.Config{})
	err := svc.UpdateSettings(context.Background(), &SystemSettings{
		OpenAISchedulerSettings: OpenAISchedulerSettings{Priority: "0", Load: "0", Queue: "0", ErrorRate: "0", TTFT: "0", Reset: "0"},
	})
	require.Equal(t, "INVALID_SCHEDULER_OVERRIDE", infraerrors.Reason(err))
}
