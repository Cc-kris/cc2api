//go:build unit

package service

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

// V07-AC66C: sticky health escape 的零值语义。
//   - 显式 sticky_escape_error_rate: 0 必须保留为 0，含义为“任何错误即逃逸”（不改写为 0.5，也不视为从不逃逸）。
//   - 显式 sticky_escape_enabled: false 必须保持关闭。
//   - 全零且未显式启用的 Config（非 load() 构造）判为关闭，不得被零值兜底重新启用。
//   - 显式 enabled=true 且阈值缺省时，补默认 15000ms / 0.5。
// 配置相关用例通过 yaml 字符串或环境变量走真实的 config.Load() 路径，不直接构造 Config。

// ac66cLoadConfig 通过真实 config.Load() 加载配置。body 为空时不写配置文件；
// kv 为成对的环境变量名与值，用于覆盖环境变量路径。
func ac66cLoadConfig(t *testing.T, body string, kv ...string) *config.Config {
	t.Helper()
	viper.Reset()
	t.Cleanup(viper.Reset)
	t.Setenv("CONFIG_FILE", "")
	t.Setenv("DATA_DIR", "")
	t.Setenv("JWT_SECRET", strings.Repeat("x", 32))
	if body != "" {
		configFile := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(configFile, []byte(body), 0o600))
		t.Setenv("CONFIG_FILE", configFile)
	}
	require.Equal(t, 0, len(kv)%2, "kv must be name/value pairs")
	for i := 0; i < len(kv); i += 2 {
		t.Setenv(kv[i], kv[i+1])
	}
	cfg, err := config.Load()
	require.NoError(t, err)
	return cfg
}

// ac66cStickyService 构造两个 OpenAI 账号（21601 为粘性账号，21602 为负载均衡候选），
// 会话已绑定到 21601。
func ac66cStickyService(t *testing.T, sessionHash string, cfg *config.Config) (*OpenAIGatewayService, *schedulerTestGatewayCache) {
	t.Helper()
	accounts := []Account{
		// 粘性账号优先级较低，负载均衡层会优先选择 21602，使逃逸结果可区分。
		{ID: 21601, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 1},
		{ID: 21602, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 0},
	}
	cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:" + sessionHash: 21601}}
	svc := &OpenAIGatewayService{
		accountRepo:        schedulerTestOpenAIAccountRepo{accounts: accounts},
		cache:              cache,
		cfg:                cfg,
		rateLimitService:   newOpenAIAdvancedSchedulerRateLimitService("true"),
		concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{acquireResults: map[int64]bool{21601: true, 21602: true}}),
		openaiAccountStats: newOpenAIAccountRuntimeStats(),
	}
	return svc, cache
}

func TestAC66C_ExplicitZeroErrorRateEscapesOnAnyError(t *testing.T) {
	ctx := context.Background()
	groupID := int64(16001)
	const sessionHash = "ac66c_explicit_zero_rate"

	// yaml 显式 error_rate: 0，阈值不写（TTFT 缺省由 setDefaults 提供 15000）。
	cfg := ac66cLoadConfig(t, `gateway:
  openai_scheduler:
    sticky_escape_enabled: true
    sticky_escape_error_rate: 0
`)
	require.True(t, cfg.Gateway.OpenAIScheduler.StickyEscapeEnabled)
	require.Equal(t, 0.0, cfg.Gateway.OpenAIScheduler.StickyEscapeErrorRate, "explicit 0 must not be rewritten to 0.5")
	require.Equal(t, 15000, cfg.Gateway.OpenAIScheduler.StickyEscapeTTFTMs)

	svc, cache := ac66cStickyService(t, sessionHash, cfg)
	escapeCfg := svc.openAIStickyEscapeConfig()
	require.True(t, escapeCfg.enabled)
	require.Equal(t, 0.0, escapeCfg.errorRate)

	// 健康账号（无错误样本，错误率 0）不逃逸：0 > 0 为假。
	selection, decision, err := svc.SelectAccountWithScheduler(ctx, &groupID, "", sessionHash, "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
	require.NoError(t, err)
	require.NotNil(t, selection)
	require.Equal(t, int64(21601), selection.Account.ID)
	require.Equal(t, openAIAccountScheduleLayerSessionSticky, decision.Layer)
	require.True(t, decision.StickySessionHit)
	if selection.ReleaseFunc != nil {
		selection.ReleaseFunc()
	}

	// 单次失败使错误率 EWMA 变为 0.2 > 0，立即逃逸到负载均衡，且不改写会话绑定。
	svc.openaiAccountStats.report(21601, false, nil)
	selection, decision, err = svc.SelectAccountWithScheduler(ctx, &groupID, "", sessionHash, "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
	require.NoError(t, err)
	require.NotNil(t, selection)
	require.Equal(t, int64(21602), selection.Account.ID)
	require.Equal(t, openAIAccountScheduleLayerLoadBalance, decision.Layer)
	require.False(t, decision.StickySessionHit)
	require.Equal(t, int64(21601), cache.sessionBindings["openai:"+sessionHash])
	if selection.ReleaseFunc != nil {
		selection.ReleaseFunc()
	}
}

func TestAC66C_ExplicitFalseKeepsStickyOnErrors(t *testing.T) {
	ctx := context.Background()
	groupID := int64(16002)
	const sessionHash = "ac66c_explicit_false"

	cfg := ac66cLoadConfig(t, `gateway:
  openai_scheduler:
    sticky_escape_enabled: false
`)
	require.False(t, cfg.Gateway.OpenAIScheduler.StickyEscapeEnabled, "explicit false must be honored")

	svc, cache := ac66cStickyService(t, sessionHash, cfg)
	require.False(t, svc.openAIStickyEscapeConfig().enabled)

	// 10 次失败使错误率 EWMA 约 0.89，远超默认阈值 0.5；关闭态下仍必须保持粘性。
	for i := 0; i < 10; i++ {
		svc.openaiAccountStats.report(21601, false, nil)
	}
	selection, decision, err := svc.SelectAccountWithScheduler(ctx, &groupID, "", sessionHash, "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
	require.NoError(t, err)
	require.NotNil(t, selection)
	require.Equal(t, int64(21601), selection.Account.ID)
	require.Equal(t, openAIAccountScheduleLayerSessionSticky, decision.Layer)
	require.True(t, decision.StickySessionHit)
	require.Equal(t, int64(21601), cache.sessionBindings["openai:"+sessionHash])
	if selection.ReleaseFunc != nil {
		selection.ReleaseFunc()
	}
}

func TestAC66C_EnvExplicitZeroAndFalseOverrideDefaults(t *testing.T) {
	// 环境变量路径：viper 的 AutomaticEnv 会把 gateway.openai_scheduler.* 映射为 GATEWAY_OPENAI_SCHEDULER_*。
	cfg := ac66cLoadConfig(t, "",
		"GATEWAY_OPENAI_SCHEDULER_STICKY_ESCAPE_ERROR_RATE", "0",
		"GATEWAY_OPENAI_SCHEDULER_STICKY_ESCAPE_ENABLED", "true",
	)
	require.Equal(t, 0.0, cfg.Gateway.OpenAIScheduler.StickyEscapeErrorRate, "env explicit 0 must be kept")
	require.True(t, cfg.Gateway.OpenAIScheduler.StickyEscapeEnabled)

	cfgOff := ac66cLoadConfig(t, "", "GATEWAY_OPENAI_SCHEDULER_STICKY_ESCAPE_ENABLED", "false")
	require.False(t, cfgOff.Gateway.OpenAIScheduler.StickyEscapeEnabled, "env explicit false must be honored")
	svc := &OpenAIGatewayService{cfg: cfgOff}
	require.False(t, svc.openAIStickyEscapeConfig().enabled)
}

func TestAC66C_ZeroValueConfigStaysDisabled(t *testing.T) {
	ctx := context.Background()
	groupID := int64(16003)
	const sessionHash = "ac66c_zero_config"

	// 非 load() 构造的全零 Config：Enabled=false，阈值全零。
	cfg := &config.Config{}
	svc, cache := ac66cStickyService(t, sessionHash, cfg)

	escapeCfg := svc.openAIStickyEscapeConfig()
	require.False(t, escapeCfg.enabled, "all-zero config must not re-enable sticky escape")

	for i := 0; i < 10; i++ {
		svc.openaiAccountStats.report(21601, false, nil)
	}
	selection, decision, err := svc.SelectAccountWithScheduler(ctx, &groupID, "", sessionHash, "gpt-5.1", nil, OpenAIUpstreamTransportAny, false)
	require.NoError(t, err)
	require.NotNil(t, selection)
	require.Equal(t, int64(21601), selection.Account.ID)
	require.Equal(t, openAIAccountScheduleLayerSessionSticky, decision.Layer)
	require.True(t, decision.StickySessionHit)
	require.Equal(t, int64(21601), cache.sessionBindings["openai:"+sessionHash])
	if selection.ReleaseFunc != nil {
		selection.ReleaseFunc()
	}
}

func TestAC66C_EnabledWithOmittedThresholdsUsesDefaults(t *testing.T) {
	// 显式 enabled=true，阈值全部缺省（零值）：补默认 15000ms / 0.5。
	cfg := &config.Config{}
	cfg.Gateway.OpenAIScheduler.StickyEscapeEnabled = true
	svc := &OpenAIGatewayService{cfg: cfg}

	escapeCfg := svc.openAIStickyEscapeConfig()
	require.True(t, escapeCfg.enabled)
	require.Equal(t, float64(15000), escapeCfg.ttftMs)
	require.Equal(t, 0.5, escapeCfg.errorRate)

	// 默认 0.5 的行为：EWMA 0.488（3 次失败）不逃逸，0.59（4 次失败）逃逸。
	scheduler := &defaultOpenAIAccountScheduler{stats: newOpenAIAccountRuntimeStats()}
	for i := 0; i < 3; i++ {
		scheduler.stats.report(21611, false, nil)
	}
	_, _, _, escaped := scheduler.shouldEscapeStickyAccount(21611, escapeCfg)
	require.False(t, escaped)
	scheduler.stats.report(21611, false, nil)
	_, _, _, escaped = scheduler.shouldEscapeStickyAccount(21611, escapeCfg)
	require.True(t, escaped)
}

func TestAC66C_TTFTZeroSemantics(t *testing.T) {
	// TTFT 0 语义：Validate 要求 ttft 为正数，因此 load() 路径中显式 0 会被补为默认 15000，
	// 与 scheduler 对零值阈值的兜底一致。
	cfg := ac66cLoadConfig(t, `gateway:
  openai_scheduler:
    sticky_escape_enabled: true
    sticky_escape_ttft_ms: 0
`)
	require.Equal(t, 15000, cfg.Gateway.OpenAIScheduler.StickyEscapeTTFTMs, "explicit ttft 0 is coerced to the 15000ms default on load")

	// scheduler 对 ttft=0 的直接构造同样视为缺省 15000。
	direct := &config.Config{}
	direct.Gateway.OpenAIScheduler.StickyEscapeEnabled = true
	direct.Gateway.OpenAIScheduler.StickyEscapeErrorRate = 0.25
	svc := &OpenAIGatewayService{cfg: direct}
	require.Equal(t, float64(15000), svc.openAIStickyEscapeConfig().ttftMs)
	require.Equal(t, 0.25, svc.openAIStickyEscapeConfig().errorRate, "explicit non-zero error rate is kept")

	// TTFT 15000 边界：14999 不逃逸，15001 逃逸。
	scheduler := &defaultOpenAIAccountScheduler{stats: newOpenAIAccountRuntimeStats()}
	escapeCfg := svc.openAIStickyEscapeConfig()
	fast := 14999
	scheduler.stats.report(21621, true, &fast)
	scheduler.stats.report(21621, true, &fast)
	_, _, _, escaped := scheduler.shouldEscapeStickyAccount(21621, escapeCfg)
	require.False(t, escaped)
	slow := 15001
	for i := 0; i < 5; i++ {
		scheduler.stats.report(21621, true, &slow)
	}
	_, _, _, escaped = scheduler.shouldEscapeStickyAccount(21621, escapeCfg)
	require.True(t, escaped)
}
