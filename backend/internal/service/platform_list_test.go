//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/stretchr/testify/require"
)

// 改造前 AllowedQuotaPlatforms 的手写列表及新增平台，作为派生等价基准。
var legacyQuotaPlatforms = []string{
	PlatformAnthropic, PlatformOpenAI, PlatformGemini, PlatformAntigravity,
	PlatformGrok, PlatformSeedace, PlatformKimi, PlatformZhipu, PlatformDeepSeek, PlatformMiniMax,
	PlatformCommandCode, PlatformCline, PlatformTypeSafe, PlatformOpenCodeGo,
}

// TestPlatformListQuotaMatchesLegacy 断言派生列表与等价基准完全相等（含顺序），
// 且不包含 ollama、composite 或任何未登记平台。
func TestPlatformListQuotaMatchesLegacy(t *testing.T) {
	require.Equal(t, legacyQuotaPlatforms, AllowedQuotaPlatforms)
	require.Equal(t, domain.QuotaPlatformIDs(), AllowedQuotaPlatforms)

	// 只允许在旧 5 项基础上补齐已登记的新增平台。
	legacyFive := []string{PlatformAnthropic, PlatformOpenAI, PlatformGemini, PlatformAntigravity, PlatformSeedace}
	require.ElementsMatch(t,
		[]string{PlatformGrok, PlatformKimi, PlatformZhipu, PlatformDeepSeek, PlatformMiniMax, PlatformCommandCode, PlatformCline, PlatformTypeSafe, PlatformOpenCodeGo},
		diffStringSets(AllowedQuotaPlatforms, legacyFive),
	)

	// 负向：非额度平台不得出现。
	require.NotContains(t, AllowedQuotaPlatforms, PlatformOllama)
	require.NotContains(t, AllowedQuotaPlatforms, "composite")
	require.False(t, IsAllowedQuotaPlatform(PlatformOllama))
	require.False(t, IsAllowedQuotaPlatform("composite"))
	require.False(t, IsAllowedQuotaPlatform("bogus"))
	for _, p := range AllowedQuotaPlatforms {
		require.True(t, IsAllowedQuotaPlatform(p), p)
	}
}

// TestPlatformListDerivedPredicatesMatchLegacy 覆盖 V06-AC02 的派生等价断言：
// seedace 是额度平台但不走 OpenAI 网关，ollama 既不是额度平台也不走 OpenAI 网关。
func TestPlatformListDerivedPredicatesMatchLegacy(t *testing.T) {
	// seedace：额度/分组平台，但无聊天网关，不应被 OpenAI 兼容路由放行。
	require.True(t, IsAllowedQuotaPlatform(PlatformSeedace))
	require.False(t, domain.UsesOpenAIGateway(PlatformSeedace))

	// ollama：无额度、无分组、无聊天网关。
	require.False(t, IsAllowedQuotaPlatform(PlatformOllama))
	require.False(t, domain.UsesOpenAIGateway(PlatformOllama))

	// 保留旧 OpenAI 账号范围并包含新接入的 MiniMax / Command Code / Cline / OpenCode，确保账号与 HTTP 网关使用同一平台判断。
	for _, p := range []string{PlatformOpenAI, PlatformGrok, PlatformKimi, PlatformZhipu, PlatformDeepSeek, PlatformMiniMax, PlatformCommandCode, PlatformCline, PlatformOpenCodeGo} {
		require.True(t, domain.UsesOpenAIGateway(p), p)
		require.True(t, (&Account{Platform: p}).IsOpenAICompatible(), p)
	}
	for _, p := range []string{PlatformAnthropic, PlatformGemini, PlatformAntigravity, PlatformSeedace, PlatformOllama, PlatformTypeSafe, "unknown"} {
		require.False(t, (&Account{Platform: p}).IsOpenAICompatible(), p)
	}
	require.False(t, (*Account)(nil).IsOpenAICompatible())
}

func TestPlatformListGatewayConsumers(t *testing.T) {
	want := []string{
		PlatformAnthropic, PlatformOpenAI, PlatformGemini, PlatformAntigravity,
		PlatformGrok, PlatformKimi, PlatformZhipu, PlatformDeepSeek, PlatformMiniMax,
		PlatformCommandCode, PlatformCline, PlatformTypeSafe, PlatformOpenCodeGo,
	}
	// AC03: every chat gateway platform gets both canonical scheduler modes.
	require.ElementsMatch(t, want, schedulerSnapshotPlatforms())
	require.ElementsMatch(t, want, model.AllPlatforms())

	const groupID int64 = 51
	buckets := schedulerCanonicalBuckets(groupID)
	require.Len(t, buckets, schedulerCanonicalBucketCount())
	for _, platform := range want {
		for _, mode := range []string{SchedulerModeSingle, SchedulerModeForced} {
			require.Contains(t, buckets, SchedulerBucket{GroupID: groupID, Platform: platform, Mode: mode})
		}
	}
	for _, bucket := range buckets {
		require.Contains(t, want, bucket.Platform)
	}
}

// TestSchedulerRealtimeBucketsTrackGatewayManifest 覆盖 outbox/账号变更实时路径的
// 平台门（bucketsForPlatform）：只有带聊天网关的平台会得到 single/forced 桶，
// mixed 桶仍限 Anthropic/Gemini；seedace、ollama、未登记和空平台即使出现在事件里
// 也不产生任何桶。返回结果必须与同一分组下全量重建的 canonical 子集完全相等，
// 即实时路径不得引入全量重建看不到的桶（改造前沿用硬编码列表时 Seedace 被索引的
// 回归就在此处）。
func TestSchedulerRealtimeBucketsTrackGatewayManifest(t *testing.T) {
	svc := &SchedulerSnapshotService{}
	groupIDs := []int64{5, 9}

	// 负向：无聊天网关、未登记与空平台不产生桶。
	for _, platform := range []string{PlatformSeedace, PlatformOllama, "composite", "unknown", ""} {
		require.Empty(t, svc.bucketsForPlatform(platform, groupIDs, nil), platform)
	}

	// 正向：网关平台集合由清单派生，且每个平台都同时产出 single 与 forced。
	gatewayPlatforms := schedulerSnapshotPlatforms()
	require.ElementsMatch(t,
		[]string{
			PlatformAnthropic, PlatformOpenAI, PlatformGemini, PlatformAntigravity,
			PlatformGrok, PlatformKimi, PlatformZhipu, PlatformDeepSeek, PlatformMiniMax,
			PlatformCommandCode, PlatformCline, PlatformTypeSafe, PlatformOpenCodeGo,
		},
		gatewayPlatforms,
	)
	for _, platform := range gatewayPlatforms {
		got := svc.bucketsForPlatform(platform, groupIDs, nil)
		require.Equal(t, canonicalBucketsForPlatform(groupIDs, platform), got, platform)
	}

	// 派生护栏：实时路径覆盖的平台与全量重建一致，且不含 seedace/ollama。
	covered := map[string]struct{}{}
	for _, bucket := range schedulerCanonicalBuckets(groupIDs[0]) {
		covered[bucket.Platform] = struct{}{}
	}
	require.ElementsMatch(t, gatewayPlatforms, mapKeys(covered))
	require.NotContains(t, covered, PlatformSeedace)
	require.NotContains(t, covered, PlatformOllama)

	// seen 去重：同一批内同平台同分组只重建一次，不同平台互不影响。
	seen := map[batchSeenKey]struct{}{}
	first := svc.bucketsForPlatform(PlatformOpenAI, groupIDs, seen)
	require.Len(t, first, 2*len(groupIDs))
	require.Empty(t, svc.bucketsForPlatform(PlatformOpenAI, groupIDs, seen))
	require.Len(t, svc.bucketsForPlatform(PlatformKimi, groupIDs, seen), 2*len(groupIDs))

	// 非网关平台既不产出桶，也不占用 seen，因此不影响同批后续的真实网关重建。
	freshSeen := map[batchSeenKey]struct{}{}
	require.Empty(t, svc.bucketsForPlatform(PlatformSeedace, groupIDs, freshSeen))
	require.Empty(t, freshSeen)
	require.Len(t, svc.bucketsForPlatform(PlatformOpenAI, groupIDs, freshSeen), 2*len(groupIDs))
}

// canonicalBucketsForPlatform 返回全量重建在 groupIDs 上为 platform 生成的桶，
// 作为实时路径的对照基准。
func canonicalBucketsForPlatform(groupIDs []int64, platform string) []SchedulerBucket {
	var out []SchedulerBucket
	for _, groupID := range groupIDs {
		for _, bucket := range schedulerCanonicalBuckets(groupID) {
			if bucket.Platform == platform {
				out = append(out, bucket)
			}
		}
	}
	return out
}

func mapKeys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestGetDefaultPlatformQuotas_DerivedKeys 验证默认额度 map 现在包含全部 9 个 key，
// 新增的 grok、kimi、zhipu、deepseek 为零值（不限制），不改变行为。
func TestGetDefaultPlatformQuotas_DerivedKeys(t *testing.T) {
	svc := newSettingServiceForPlatformQuotaTest(nil)
	got, err := svc.GetDefaultPlatformQuotas(context.Background())
	require.NoError(t, err)

	require.Len(t, got, len(AllowedQuotaPlatforms))
	for _, p := range AllowedQuotaPlatforms {
		pq, ok := got[p]
		require.True(t, ok, "missing platform key %q", p)
		require.NotNil(t, pq, "platform %q must be non-nil zero value", p)
		require.Nil(t, pq.DailyLimitUSD, p)
		require.Nil(t, pq.WeeklyLimitUSD, p)
		require.Nil(t, pq.MonthlyLimitUSD, p)
	}
	// 新增的五项必须为零值（不限制）。
	for _, p := range []string{PlatformGrok, PlatformKimi, PlatformZhipu, PlatformDeepSeek, PlatformMiniMax} {
		pq := got[p]
		require.NotNil(t, pq, p)
		require.Nil(t, pq.DailyLimitUSD, p)
		require.Nil(t, pq.WeeklyLimitUSD, p)
		require.Nil(t, pq.MonthlyLimitUSD, p)
	}
	// ollama 不在默认额度 map 中。
	require.NotContains(t, got, PlatformOllama)
}

// TestGetDefaultPlatformQuotas_ConfiguredValuesPreserved 验证已配置值在派生 map 中正确覆盖零值。
func TestGetDefaultPlatformQuotas_ConfiguredValuesPreserved(t *testing.T) {
	svc := newSettingServiceForPlatformQuotaTest(map[string]string{
		SettingKeyDefaultPlatformQuotas: `{"grok":{"daily":1.5},"kimi":{"monthly":0}}`,
	})
	got, err := svc.GetDefaultPlatformQuotas(context.Background())
	require.NoError(t, err)

	require.NotNil(t, got[PlatformGrok].DailyLimitUSD)
	require.Equal(t, 1.5, *got[PlatformGrok].DailyLimitUSD)
	require.NotNil(t, got[PlatformKimi].MonthlyLimitUSD)
	require.Equal(t, 0.0, *got[PlatformKimi].MonthlyLimitUSD)
	// 未配置平台仍为零值。
	require.Nil(t, got[PlatformZhipu].DailyLimitUSD)
	require.Nil(t, got[PlatformDeepSeek].WeeklyLimitUSD)
}

// diffStringSets 返回 a 中不在 b 里的元素（保持 a 的顺序）。
func diffStringSets(a, b []string) []string {
	inB := make(map[string]struct{}, len(b))
	for _, s := range b {
		inB[s] = struct{}{}
	}
	var out []string
	for _, s := range a {
		if _, ok := inB[s]; !ok {
			out = append(out, s)
		}
	}
	return out
}
