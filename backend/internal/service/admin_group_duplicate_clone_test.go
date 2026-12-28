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
	audioRT := 0.06
	audioTTS := 12.0
	audioSTT := 0.15
	fallback := int64(7)
	maxTok := 4096
	dec := mustDecimal(t, "0.5")
	src := &Group{
		ID:                   42,
		Name:                 "Source",
		Status:               StatusActive,
		DailyLimitUSD:        &limit,
		FallbackGroupID:      &fallback,
		SearchPricePer1K:             &dec,
		VideoPrice480P:               &limit,
		AudioRealtimePricePerMin:     &audioRT,
		AudioTTSPricePerMillionChars: &audioTTS,
		AudioSTTPricePerHour:         &audioSTT,
		SupportedModelScopes:         []string{"claude"},
		ModelRouting:         map[string][]int64{"gpt-*": {1, 2}},
		ModelAllowlist:       map[string][]string{GroupModelAllowlistPatternsKey: {"gpt-4*", "gpt-5*"}},
		I18n: GroupI18n{
			"en": {"name": "EN name", "description": "EN desc"},
			"zh": {"name": "中文名称", "description": "中文描述"},
		},
		ProfitControlEnabled:      true,
		ProfitMinMargin:           0.2,
		ProfitSafetyBuffer:        0.05,
		AllowMessagesDispatch:     true,
		AllowLive:                 true,
		FailoverOnAnyError:        true,
		LongContextPricingEnabled: true,
		ModelPricing: map[string]GroupModelPricing{
			"m": {
				Input:                      "1",
				Intervals:                  []GroupPricingInterval{{MinTokens: 0, MaxTokens: &maxTok, Input: "2"}},
				ReasoningEffortMultipliers: map[string]string{"high": "1.5"},
			},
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
	require.True(t, dup.AllowMessagesDispatch)
	require.True(t, dup.AllowLive)
	require.Equal(t, src.FailoverOnAnyError, dup.FailoverOnAnyError)
	require.Equal(t, src.LongContextPricingEnabled, dup.LongContextPricingEnabled)
	require.Equal(t, src.ModelPricing, dup.ModelPricing)
	require.Equal(t, src.ModelAllowlist, dup.ModelAllowlist)
	require.Equal(t, src.I18n, dup.I18n)
	require.Equal(t, src.ProfitControlEnabled, dup.ProfitControlEnabled)
	require.Equal(t, src.ProfitMinMargin, dup.ProfitMinMargin)
	require.Equal(t, src.ProfitSafetyBuffer, dup.ProfitSafetyBuffer)

	dup.ModelPricing["new"] = GroupModelPricing{Input: "3"}
	dup.ModelPricing["m"].ReasoningEffortMultipliers["high"] = "5"
	dup.ModelAllowlist[GroupModelAllowlistPatternsKey][0] = "dup-*"
	dup.I18n["en"]["name"] = "Duplicate name"
	require.NotContains(t, src.ModelPricing, "new")
	require.Equal(t, "1.5", src.ModelPricing["m"].ReasoningEffortMultipliers["high"])
	require.Equal(t, "gpt-4*", src.ModelAllowlist[GroupModelAllowlistPatternsKey][0])
	require.Equal(t, "EN name", src.I18n["en"]["name"])

	// Mutate the source everywhere the clone could alias it.
	*src.DailyLimitUSD = 99
	*src.FallbackGroupID = 99
	*src.VideoPrice480P = 99
	*src.AudioRealtimePricePerMin = 9.9
	*src.AudioTTSPricePerMillionChars = 99.9
	*src.AudioSTTPricePerHour = 8.8
	src.SupportedModelScopes[0] = "changed"
	src.ModelRouting["gpt-*"][0] = 99
	src.ModelAllowlist[GroupModelAllowlistPatternsKey][1] = "source-*"
	src.I18n["zh"]["description"] = "源描述"
	src.ModelPricing["m"].Intervals[0].Input = "99"
	*src.ModelPricing["m"].Intervals[0].MaxTokens = 1
	src.MessagesDispatchModelConfig.ExactModelMappings["a"] = "zzz"
	src.VideoModelPrices["grok-imagine-video-1.5"]["720p"] = 9.9
	src.ModelsListConfig.Models[0] = "changed"
	*src.SearchPricePer1K = mustDecimal(t, "9")

	require.Equal(t, 10.0, *dup.DailyLimitUSD)
	require.Equal(t, int64(7), *dup.FallbackGroupID)
	require.Equal(t, 10.0, *dup.VideoPrice480P)
	require.Equal(t, 0.06, *dup.AudioRealtimePricePerMin)
	require.Equal(t, 12.0, *dup.AudioTTSPricePerMillionChars)
	require.Equal(t, 0.15, *dup.AudioSTTPricePerHour)
	require.Equal(t, []string{"claude"}, dup.SupportedModelScopes)
	require.Equal(t, []int64{1, 2}, dup.ModelRouting["gpt-*"])
	require.Equal(t, []string{"dup-*", "gpt-5*"}, dup.ModelAllowlist[GroupModelAllowlistPatternsKey])
	require.Equal(t, "source-*", src.ModelAllowlist[GroupModelAllowlistPatternsKey][1])
	require.Equal(t, "Duplicate name", dup.I18n["en"]["name"])
	require.Equal(t, "中文描述", dup.I18n["zh"]["description"])
	require.Equal(t, "源描述", src.I18n["zh"]["description"])
	require.Equal(t, src.ProfitControlEnabled, dup.ProfitControlEnabled)
	require.Equal(t, src.ProfitMinMargin, dup.ProfitMinMargin)
	require.Equal(t, src.ProfitSafetyBuffer, dup.ProfitSafetyBuffer)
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
	require.Nil(t, dup.I18n)
	require.Nil(t, dup.ModelAllowlist)

	empty := cloneGroupForDuplicate(&Group{
		Name:           "empty",
		I18n:           GroupI18n{},
		ModelAllowlist: map[string][]string{},
	})
	require.NotNil(t, empty.I18n)
	require.Empty(t, empty.I18n)
	require.NotNil(t, empty.ModelAllowlist)
	require.Empty(t, empty.ModelAllowlist)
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
