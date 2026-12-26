//go:build unit

package service

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/stretchr/testify/require"
)

func antigravityQuotaSummaryFixtureT38() *antigravity.QuotaSummaryResponse {
	return &antigravity.QuotaSummaryResponse{Groups: []antigravity.QuotaSummaryGroup{
		{DisplayName: "Gemini Models", Description: "Shared Gemini windows", Buckets: []antigravity.QuotaSummaryBucket{
			{BucketID: "gemini-weekly", Window: "weekly", ResetTime: "2026-11-11T15:52:48Z", RemainingFraction: 0.75},
			{BucketID: "gemini-5h", Window: "5h", ResetTime: "2026-11-04T20:52:48Z", RemainingFraction: 0.4},
		}},
		{DisplayName: "Claude and GPT", Buckets: []antigravity.QuotaSummaryBucket{
			{BucketID: "3p-5h", Window: "5h", RemainingFraction: 1},
			{BucketID: "3p-weekly", Window: "weekly", ResetTime: "invalid", RemainingFraction: 1.2},
		}},
		{DisplayName: "empty"},
	}}
}

func TestBuildAntigravityQuotaGroupsT38(t *testing.T) {
	groups := buildAntigravityQuotaGroups(antigravityQuotaSummaryFixtureT38())
	require.Len(t, groups, 2)
	require.Equal(t, "gemini", groups[0].Key)
	require.Equal(t, "Gemini Models", groups[0].Name)
	require.Equal(t, []string{"5h", "weekly"}, []string{groups[0].Windows[0].Window, groups[0].Windows[1].Window})
	require.InDelta(t, 60, groups[0].Windows[0].Utilization, 0.001)
	require.InDelta(t, 25, groups[0].Windows[1].Utilization, 0.001)
	require.Equal(t, "2026-11-04T20:52:48Z", groups[0].Windows[0].ResetsAt.UTC().Format(time.RFC3339))
	require.Equal(t, "3p", groups[1].Key)
	require.Nil(t, groups[1].Windows[1].ResetsAt)
	require.Equal(t, float64(0), groups[1].Windows[1].Utilization)
	require.Nil(t, buildAntigravityQuotaGroups(nil))
	require.Nil(t, buildAntigravityQuotaGroups(&antigravity.QuotaSummaryResponse{}))
}

func TestUsageInfoAntigravityQuotaGroupsJSONT38(t *testing.T) {
	info := &UsageInfo{AntigravityQuotaGroups: buildAntigravityQuotaGroups(antigravityQuotaSummaryFixtureT38())}
	raw, err := json.Marshal(info)
	require.NoError(t, err)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(raw, &decoded))
	groups, ok := decoded["antigravity_quota_groups"].([]any)
	require.True(t, ok)
	require.Equal(t, "gemini", groups[0].(map[string]any)["key"])

	raw, err = json.Marshal(&UsageInfo{})
	require.NoError(t, err)
	require.NotContains(t, string(raw), "antigravity_quota_groups")
}
