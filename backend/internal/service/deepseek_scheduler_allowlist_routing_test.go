package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// deepSeekSchedulerRepo 在 mock 之上记录模型冷却写入，并把 model_rate_limits
// 写进账号 Extra。mock 列出的账号副本与原账号共享 Extra map，因此调度器下一次
// 选择能看到这次冷却，与真实仓储把冷却持久化到账号 extra 的行为一致。
type deepSeekSchedulerRepo struct {
	// 未覆盖的 AccountRepository 方法若被调用会因 nil 接口 panic，便于暴露测试遗漏。
	AccountRepository
	accounts            []Account
	accountsByID        map[int64]*Account
	modelCooldownWrites int
}

func (r *deepSeekSchedulerRepo) ListSchedulableByGroupIDAndPlatform(_ context.Context, _ int64, platform string) ([]Account, error) {
	var result []Account
	for _, acc := range r.accounts {
		if acc.Platform == platform && acc.IsSchedulable() {
			result = append(result, acc)
		}
	}
	return result, nil
}

func (r *deepSeekSchedulerRepo) SetModelRateLimit(_ context.Context, id int64, scope string, resetAt time.Time) error {
	account := r.accountsByID[id]
	if account == nil {
		return nil
	}
	r.modelCooldownWrites++
	limits, _ := account.Extra[modelRateLimitsKey].(map[string]any)
	if limits == nil {
		limits = map[string]any{}
		account.Extra[modelRateLimitsKey] = limits
	}
	limits[scope] = map[string]any{"rate_limit_reset_at": resetAt.UTC().Format(time.RFC3339)}
	return nil
}

// deepSeekSchedulerAccount 构造无 model_mapping 的 DeepSeek API Key 账号，
// 因此模型准入只由官方名单决定。
func deepSeekSchedulerAccount(id int64) Account {
	account := Account{
		ID:          id,
		Name:        "deepseek-sched",
		Type:        AccountTypeAPIKey,
		Platform:    PlatformDeepSeek,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-synthetic"},
		Extra:       map[string]any{},
	}
	account.PrepareSharedSnapshot()
	return account
}

func TestDeepSeekSchedulerOfficialAllowlistAndModelNotFoundRouting(t *testing.T) {
	ctx := context.Background()
	groupID := int64(7)

	first := deepSeekSchedulerAccount(1)
	second := deepSeekSchedulerAccount(2)
	repo := &deepSeekSchedulerRepo{
		accounts:     []Account{first, second},
		accountsByID: map[int64]*Account{1: &first, 2: &second},
	}
	gateway := &OpenAIGatewayService{accountRepo: repo}
	rateLimit := &RateLimitService{accountRepo: repo}

	selectFor := func(model string, excluded map[int64]struct{}) (int64, error) {
		selected, _, err := gateway.selectCompatiblePlatformAccount(
			ctx, &groupID, "", model, excluded, OpenAIEndpointCapabilityResponses, PlatformDeepSeek,
		)
		if err != nil {
			return 0, err
		}
		if selected.ReleaseFunc != nil {
			defer selected.ReleaseFunc()
		}
		return selected.Account.ID, nil
	}

	t.Run("official_allowlist_model_is_routed", func(t *testing.T) {
		for _, model := range []string{"deepseek-flash", "deepseek-v4-pro"} {
			id, err := selectFor(model, nil)
			require.NoError(t, err, "official model %q must reach a DeepSeek account", model)
			require.Contains(t, []int64{1, 2}, id)
		}
	})

	t.Run("unlisted_model_gets_no_default_fallback", func(t *testing.T) {
		for _, model := range []string{"deepseek-v9", "gpt-4o"} {
			id, err := selectFor(model, nil)
			require.ErrorIs(t, err, ErrNoAvailableAccounts, "unlisted model %q must not be routed", model)
			require.Zero(t, id)
		}
	})

	t.Run("model_not_found_cools_only_that_model_and_reroutes", func(t *testing.T) {
		failed, err := selectFor("deepseek-flash", nil)
		require.NoError(t, err)
		other := int64(3) - failed

		// 非模型错误的 404 不得触发模型冷却。
		notModelErr := upstreamErrorModelContext(ctx, []string{"deepseek-flash"})
		require.False(t, rateLimit.handleModelScopedUpstreamError(
			notModelErr, repo.accountsByID[failed], 404, []byte(`{"error":{"code":"not_found"}}`),
		))
		require.Zero(t, repo.modelCooldownWrites)

		// 官方模型返回 404 model_not_found：只冷却该账号的这一个模型。
		modelCtx := upstreamErrorModelContext(ctx, []string{"deepseek-flash"})
		require.True(t, rateLimit.handleModelScopedUpstreamError(
			modelCtx, repo.accountsByID[failed], 404, []byte(`{"error":{"code":"model_not_found","message":"Model Not Exist"}}`),
		))
		require.Equal(t, 1, repo.modelCooldownWrites)

		rerouted, err := selectFor("deepseek-flash", nil)
		require.NoError(t, err)
		require.Equal(t, other, rerouted, "冷却后 deepseek-flash 必须改走另一个账号")

		onlyOther := map[int64]struct{}{other: {}}
		_, err = selectFor("deepseek-flash", onlyOther)
		require.ErrorIs(t, err, ErrNoAvailableAccounts, "冷却账号对 deepseek-flash 不可再调度")

		stillServed, err := selectFor("deepseek-v4-pro", onlyOther)
		require.NoError(t, err)
		require.Equal(t, failed, stillServed, "冷却只作用于 deepseek-flash，同账号的 deepseek-v4-pro 仍可调度")
	})
}
