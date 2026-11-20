package service

import (
	"strings"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

func TestDuplicateGroupNameTruncatesAndNumbers(t *testing.T) {
	require.Equal(t, "Base (Copy)", duplicateGroupName(" Base ", 1))
	require.Equal(t, "Base (Copy 2)", duplicateGroupName("Base", 2))
	long := strings.Repeat("名", 120)
	got := duplicateGroupName(long, 1)
	require.Equal(t, maxGroupNameRunes, len([]rune(got)))
	require.True(t, strings.HasSuffix(got, " (Copy)"))
}

func TestDuplicateGroupOperationIDIsScopedAndHashed(t *testing.T) {
	require.Empty(t, duplicateGroupOperationID(1, "admin:1", "   "))
	a := duplicateGroupOperationID(1, "admin:1", "key-a")
	require.Len(t, a, 64)
	require.NotContains(t, a, "key-a")
	require.Equal(t, a, duplicateGroupOperationID(1, "admin:1", " key-a "))
	require.NotEqual(t, a, duplicateGroupOperationID(2, "admin:1", "key-a"))
	require.NotEqual(t, a, duplicateGroupOperationID(1, "admin:2", "key-a"))
}

func TestCloneGroupForDuplicateDeepCopiesConfiguration(t *testing.T) {
	limit := 10.0
	fallback := int64(7)
	maxTok := 4096
	dec := mustDecimal(t, "0.5")
	src := &Group{
		ID:                   42,
		Name:                 "Source",
		Status:               StatusActive,
		DailyLimitUSD:        &limit,
		FallbackGroupID:      &fallback,
		SearchPricePer1K:     &dec,
		VideoPrice480P:       &limit,
		SupportedModelScopes: []string{"claude"},
		ModelRouting:         map[string][]int64{"gpt-*": {1, 2}},
		ModelPricing: map[string]GroupModelPricing{
			"m": {Input: "1", Intervals: []GroupPricingInterval{{MinTokens: 0, MaxTokens: &maxTok, Input: "2"}}},
		},
		MessagesDispatchModelConfig: OpenAIMessagesDispatchModelConfig{
			ExactModelMappings: map[string]string{"a": "b"},
		},
		ModelsListConfig: GroupModelsListConfig{Enabled: true, Models: []string{"model-b", "model-a"}},
		VideoModelPrices: map[string]map[string]float64{
			"grok-imagine-video-1.5": {"720p": 0.2},
		},
	}

	dup := cloneGroupForDuplicate(src)
	require.Equal(t, duplicateGroupName("Source", 1), dup.Name)
	require.Equal(t, StatusActive, src.Status)
	require.Equal(t, duplicateGroupInactiveStatus, dup.Status)
	require.Zero(t, dup.ID)

	// Mutate the source everywhere the clone could alias it.
	*src.DailyLimitUSD = 99
	*src.FallbackGroupID = 99
	*src.VideoPrice480P = 99
	src.SupportedModelScopes[0] = "changed"
	src.ModelRouting["gpt-*"][0] = 99
	src.ModelPricing["m"].Intervals[0].Input = "99"
	*src.ModelPricing["m"].Intervals[0].MaxTokens = 1
	src.MessagesDispatchModelConfig.ExactModelMappings["a"] = "zzz"
	src.VideoModelPrices["grok-imagine-video-1.5"]["720p"] = 9.9
	src.ModelsListConfig.Models[0] = "changed"
	*src.SearchPricePer1K = mustDecimal(t, "9")

	require.Equal(t, 10.0, *dup.DailyLimitUSD)
	require.Equal(t, int64(7), *dup.FallbackGroupID)
	require.Equal(t, 10.0, *dup.VideoPrice480P)
	require.Equal(t, []string{"claude"}, dup.SupportedModelScopes)
	require.Equal(t, []int64{1, 2}, dup.ModelRouting["gpt-*"])
	require.Equal(t, "1", dup.ModelPricing["m"].Input)
	require.Equal(t, "2", dup.ModelPricing["m"].Intervals[0].Input)
	require.Equal(t, 4096, *dup.ModelPricing["m"].Intervals[0].MaxTokens)
	require.Equal(t, "b", dup.MessagesDispatchModelConfig.ExactModelMappings["a"])
	require.Equal(t, 0.2, dup.VideoModelPrices["grok-imagine-video-1.5"]["720p"])
	require.Equal(t, GroupModelsListConfig{Enabled: true, Models: []string{"model-b", "model-a"}}, dup.ModelsListConfig)
	require.Equal(t, "0.5", dup.SearchPricePer1K.String())
}

func TestCloneGroupForDuplicatePreservesNilAndEmptyShape(t *testing.T) {
	dup := cloneGroupForDuplicate(&Group{Name: "x"})
	require.Nil(t, dup.DailyLimitUSD)
	require.Nil(t, dup.VideoModelPrices)
	require.Nil(t, dup.ModelRouting)
	require.Nil(t, dup.ModelPricing)
	require.Nil(t, dup.SupportedModelScopes)
	require.Nil(t, dup.MessagesDispatchModelConfig.ExactModelMappings)
}

func TestNormalizeVideoModelPricesRejectsInvalidAndKeepsUnknownFuture(t *testing.T) {
	ok, err := NormalizeVideoModelPrices(map[string]map[string]float64{
		"grok-imagine-video-2.0": {"720p": 0.3},
	})
	require.NoError(t, err)
	require.Equal(t, 0.3, ok["grok-imagine-video-2.0"]["720p"])

	_, err = NormalizeVideoModelPrices(map[string]map[string]float64{"grok-imagine-video-1.5": {"720p": -1}})
	require.Error(t, err)
	_, err = NormalizeVideoModelPrices(map[string]map[string]float64{"grok-imagine-video-1.5": {"999p": 1}})
	require.Error(t, err)
	_, err = NormalizeVideoModelPrices(map[string]map[string]float64{"gpt-5": {"720p": 1}})
	require.Error(t, err)
}

func mustDecimal(t *testing.T, value string) decimal.Decimal {
	t.Helper()
	d, err := decimal.NewFromString(value)
	require.NoError(t, err)
	return d
}
