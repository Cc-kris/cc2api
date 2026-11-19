//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/stretchr/testify/require"
)

// 改造前 AllowedQuotaPlatforms 的手写列表（9 项），作为派生等价基准。
var legacyQuotaPlatforms = []string{
	PlatformAnthropic, PlatformOpenAI, PlatformGemini, PlatformAntigravity,
	PlatformGrok, PlatformSeedace, PlatformKimi, PlatformZhipu, PlatformDeepSeek,
}

// TestPlatformListQuotaMatchesLegacy 断言派生列表与旧手写列表完全相等（含顺序），
// 差异只允许新增 grok、kimi、zhipu、deepseek 四项（相对更早的 5 项基线），
// 且不包含 ollama、composite 或任何未登记平台。
func TestPlatformListQuotaMatchesLegacy(t *testing.T) {
	require.Equal(t, legacyQuotaPlatforms, AllowedQuotaPlatforms)
	require.Equal(t, domain.QuotaPlatformIDs(), AllowedQuotaPlatforms)

	// 只允许新增的四项（grok/kimi/zhipu/deepseek 在旧 5 项基础上补齐）。
	legacyFive := []string{PlatformAnthropic, PlatformOpenAI, PlatformGemini, PlatformAntigravity, PlatformSeedace}
	require.ElementsMatch(t,
		[]string{PlatformGrok, PlatformKimi, PlatformZhipu, PlatformDeepSeek},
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

	// 保留旧 OpenAI 账号范围，确保账号与 HTTP 网关使用同一平台判断。
	for _, p := range []string{PlatformOpenAI, PlatformGrok, PlatformKimi, PlatformZhipu, PlatformDeepSeek} {
		require.True(t, domain.UsesOpenAIGateway(p), p)
		require.True(t, (&Account{Platform: p}).IsOpenAICompatible(), p)
	}
	for _, p := range []string{PlatformAnthropic, PlatformGemini, PlatformAntigravity, PlatformSeedace, PlatformOllama, "unknown"} {
		require.False(t, (&Account{Platform: p}).IsOpenAICompatible(), p)
	}
	require.False(t, (*Account)(nil).IsOpenAICompatible())
}

func TestPlatformListGatewayConsumers(t *testing.T) {
	want := []string{
		PlatformAnthropic, PlatformOpenAI, PlatformGemini, PlatformAntigravity,
		PlatformGrok, PlatformKimi, PlatformZhipu, PlatformDeepSeek,
	}
	// AC03: every chat gateway platform gets both canonical scheduler modes.
	require.ElementsMatch(t, want, schedulerSnapshotPlatforms())
	require.ElementsMatch(t, want, model.AllPlatforms())

	const groupID int64 = 51
	buckets := schedulerCanonicalBuckets(groupID)
	for _, platform := range want {
		for _, mode := range []string{SchedulerModeSingle, SchedulerModeForced} {
			require.Contains(t, buckets, SchedulerBucket{GroupID: groupID, Platform: platform, Mode: mode})
		}
	}
	for _, bucket := range buckets {
		require.Contains(t, want, bucket.Platform)
	}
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
	// 新增的四项必须为零值（不限制）。
	for _, p := range []string{PlatformGrok, PlatformKimi, PlatformZhipu, PlatformDeepSeek} {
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
