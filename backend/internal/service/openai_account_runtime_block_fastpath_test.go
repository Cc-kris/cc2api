//go:build unit

package service

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestOpenAI429FastPath_MarksOAuthAccountCoolingDown(t *testing.T) {
	svc := &OpenAIGatewayService{}
	account := &Account{ID: 42, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	apiKeyAccount := &Account{ID: 43, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}

	shouldDisable := svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusTooManyRequests, http.Header{}, nil)
	apiKeyShouldDisable := svc.handleOpenAIAccountUpstreamError(context.Background(), apiKeyAccount, http.StatusTooManyRequests, http.Header{}, nil)

	require.False(t, shouldDisable)
	require.False(t, apiKeyShouldDisable)
	// AC105: an ordinary OpenAI OAuth 429 opens the bounded same-account retry
	// window instead of immediately parking the account; API key keeps the old
	// no-block behavior.
	require.False(t, svc.isOpenAIAccountRuntimeBlocked(account))
	require.True(t, svc.shouldRetryOpenAIOAuth429OnSameAccount(account, http.StatusTooManyRequests, false))
	require.False(t, svc.isOpenAIAccountRuntimeBlocked(apiKeyAccount))

	// Once the retry window expires, the next 429 parks the account as before.
	svc.openaiOAuth429RetryStartedAt.Store(account.ID, time.Now().Add(-openAIOAuth429RetryWindow-time.Second))
	_ = svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusTooManyRequests, http.Header{}, nil)
	require.True(t, svc.isOpenAIAccountRuntimeBlocked(account))
}

func TestOpenAIRuntimeBlock_AppliesToOpenAIAPIKeyWhenRateLimitServiceStopsScheduling(t *testing.T) {
	svc := &OpenAIGatewayService{}
	account := &Account{ID: 44, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}

	svc.BlockAccountScheduling(account, time.Time{}, "custom_error_code")

	require.True(t, svc.isOpenAIAccountRuntimeBlocked(account))
}

func TestOpenAIRuntimeBlock_DoesNotApplyToOtherPlatforms(t *testing.T) {
	svc := &OpenAIGatewayService{}
	account := &Account{ID: 45, Platform: PlatformGemini, Type: AccountTypeOAuth}

	svc.BlockAccountScheduling(account, time.Time{}, "custom_error_code")

	require.False(t, svc.isOpenAIAccountRuntimeBlocked(account))
}

func TestOpenAIRuntimeBlocker_IgnoresNonOpenAIFromRateLimitService(t *testing.T) {
	gateway := &OpenAIGatewayService{}
	repo := &rateLimitAccountRepoStub{}
	rateLimitService := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
	rateLimitService.SetAccountRuntimeBlocker(gateway)
	account := &Account{ID: 45, Platform: PlatformGemini, Type: AccountTypeOAuth}

	shouldDisable := rateLimitService.HandleUpstreamError(context.Background(), account, http.StatusForbidden, http.Header{}, []byte("forbidden"))

	require.True(t, shouldDisable)
	require.False(t, gateway.isOpenAIAccountRuntimeBlocked(account))
}

func TestOpenAIRuntimeBlock_DoesNotShortenExistingBlock(t *testing.T) {
	svc := &OpenAIGatewayService{}
	account := &Account{ID: 46, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	longUntil := time.Now().Add(10 * time.Minute)

	svc.BlockAccountScheduling(account, longUntil, "oauth_401")
	svc.BlockAccountScheduling(account, time.Time{}, "upstream_disable")

	value, ok := svc.openaiAccountRuntimeBlockUntil.Load(account.ID)
	require.True(t, ok)
	actualUntil, ok := value.(time.Time)
	require.True(t, ok)
	require.WithinDuration(t, longUntil, actualUntil, time.Second)
}

func TestOpenAIRuntimeBlock_ClearAccountSchedulingBlock(t *testing.T) {
	svc := &OpenAIGatewayService{}
	account := &Account{ID: 47, Platform: PlatformOpenAI, Type: AccountTypeOAuth}

	svc.BlockAccountScheduling(account, time.Now().Add(time.Minute), "429")
	require.True(t, svc.isOpenAIAccountRuntimeBlocked(account))

	svc.ClearAccountSchedulingBlock(account.ID)
	require.False(t, svc.isOpenAIAccountRuntimeBlocked(account))
}

func TestShouldStopOpenAIOAuth429Failover_OnlyDuringStorm(t *testing.T) {
	svc := &OpenAIGatewayService{}
	account := &Account{ID: 42, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	apiKeyAccount := &Account{ID: 43, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	state := OpenAIOAuth429FailoverState{}

	require.False(t, svc.ShouldStopOpenAIOAuth429Failover(account, http.StatusTooManyRequests, 1, &state))

	for i := 0; i < openAIOAuth429StormThreshold; i++ {
		svc.recordOpenAIOAuth429()
	}

	require.True(t, svc.ShouldStopOpenAIOAuth429Failover(account, http.StatusTooManyRequests, 1, &state))
	require.False(t, svc.ShouldStopOpenAIOAuth429Failover(apiKeyAccount, http.StatusTooManyRequests, 1, &state))
	require.False(t, svc.ShouldStopOpenAIOAuth429Failover(account, http.StatusInternalServerError, 1, &state))
	require.False(t, svc.ShouldStopOpenAIOAuth429Failover(account, http.StatusTooManyRequests, 0, &state))
}

func TestShouldStopOpenAIOAuth429Failover_GrokAllowsExactlyOneFollowup(t *testing.T) {
	svc := &OpenAIGatewayService{}
	grokOAuth := &Account{ID: 51, Platform: PlatformGrok, Type: AccountTypeOAuth}
	grokAPIKey := &Account{ID: 52, Platform: PlatformGrok, Type: AccountTypeAPIKey}

	t.Run("second failure stops regardless of auth type", func(t *testing.T) {
		state := OpenAIOAuth429FailoverState{}
		require.False(t, svc.ShouldStopOpenAIOAuth429Failover(grokOAuth, http.StatusTooManyRequests, 1, &state))
		require.True(t, svc.ShouldStopOpenAIOAuth429Failover(grokAPIKey, http.StatusInternalServerError, 2, &state))
	})

	t.Run("non-429 does not arm followup budget", func(t *testing.T) {
		state := OpenAIOAuth429FailoverState{}
		require.False(t, svc.ShouldStopOpenAIOAuth429Failover(grokOAuth, http.StatusInternalServerError, 1, &state))
		require.False(t, svc.ShouldStopOpenAIOAuth429Failover(grokAPIKey, http.StatusTooManyRequests, 2, &state))
	})
}

type openAI429ModelRateLimitRepo struct {
	rateLimit429AccountRepoStub
	setModelRateLimitCalls int
	lastModelRateLimitKey  string
	lastModelRateLimitTill time.Time
}

func (r *openAI429ModelRateLimitRepo) SetModelRateLimit(_ context.Context, _ int64, scope string, resetAt time.Time) error {
	r.setModelRateLimitCalls++
	r.lastModelRateLimitKey = scope
	r.lastModelRateLimitTill = resetAt
	return nil
}

func TestOpenAI429FastPath_DoesNotBlockOAuthWhenFallbackDisabled(t *testing.T) {
	repo := &rateLimit429AccountRepoStub{}
	settingRepo := newMockSettingRepo()
	settingRepo.data[SettingKeyRateLimit429CooldownSettings] = `{"enabled":false,"cooldown_seconds":12}`
	rateLimitService := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
	rateLimitService.SetSettingService(NewSettingService(settingRepo, &config.Config{}))
	svc := &OpenAIGatewayService{rateLimitService: rateLimitService}
	rateLimitService.SetAccountRuntimeBlocker(svc)
	account := &Account{ID: 425, Platform: PlatformOpenAI, Type: AccountTypeOAuth}

	svc.markOpenAIOAuth429RateLimited(context.Background(), account, http.Header{}, []byte(`{"detail":"Rate limit exceeded"}`))

	require.False(t, svc.isOpenAIAccountRuntimeBlocked(account), "disabled 429 fallback must not create an OAuth runtime cooldown")
	require.Zero(t, repo.rateLimitCalls, "disabled 429 fallback must not persist a scheduler cooldown")
}

func TestOpenAI429FastPath_DoesNotBlockOAuthWhenQuotaWindowIsNotExhausted(t *testing.T) {
	repo := &rateLimit429AccountRepoStub{}
	settingRepo := newMockSettingRepo()
	settingRepo.data[SettingKeyRateLimit429CooldownSettings] = `{"enabled":false,"cooldown_seconds":12}`
	rateLimitService := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
	rateLimitService.SetSettingService(NewSettingService(settingRepo, &config.Config{}))
	svc := &OpenAIGatewayService{rateLimitService: rateLimitService}
	rateLimitService.SetAccountRuntimeBlocker(svc)
	account := &Account{ID: 426, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	headers := http.Header{}
	headers.Set("x-codex-primary-used-percent", "37")
	headers.Set("x-codex-primary-reset-after-seconds", "604800")
	headers.Set("x-codex-primary-window-minutes", "10080")
	headers.Set("x-codex-secondary-used-percent", "20")
	headers.Set("x-codex-secondary-reset-after-seconds", "3600")
	headers.Set("x-codex-secondary-window-minutes", "300")

	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusTooManyRequests, headers, []byte(`{"detail":"Rate limit exceeded"}`))

	require.False(t, svc.isOpenAIAccountRuntimeBlocked(account), "non-exhausted quota headers must use the configurable fallback")
	require.Zero(t, repo.rateLimitCalls, "non-exhausted quota headers must not persist a long scheduler cooldown")
}

func TestOpenAIWSErrorEvent_OrdinaryModelIgnoresHandshakeQuotaHeaders(t *testing.T) {
	repo := &openAI429ModelRateLimitRepo{}
	rateLimits := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
	svc := &OpenAIGatewayService{rateLimitService: rateLimits}
	rateLimits.SetAccountRuntimeBlocker(svc)
	account := &Account{ID: 430, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	headers := http.Header{}
	headers.Set("x-codex-primary-used-percent", "100")
	headers.Set("x-codex-primary-reset-after-seconds", "604800")
	headers.Set("x-codex-primary-window-minutes", "10080")
	payload := []byte(`{"type":"error","error":{"type":"rate_limit_error","code":"rate_limit_exceeded"}}`)

	svc.persistOpenAIWSRateLimitSignal(context.Background(), account, headers, payload, "rate_limit_exceeded", "rate_limit_error", "quota exhausted", "gpt-5.3-codex")

	require.Zero(t, repo.setModelRateLimitCalls)
	if repo.rateLimitCalls > 0 {
		require.Less(t, time.Until(repo.lastRateLimitReset), time.Minute, "stale handshake quota headers must not persist a long account cooldown")
	}
	if until, ok := svc.openaiAccountRuntimeBlockUntil.Load(account.ID); ok {
		require.True(t, until.(time.Time).Before(time.Now().Add(time.Minute)), "ordinary-model semantic 429 must use the short fallback cooldown")
	}
}

func TestOpenAIWSErrorEvent_SparkQuotaUsesHandshakeQuotaHeaders(t *testing.T) {
	repo := &openAI429ModelRateLimitRepo{}
	rateLimits := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
	svc := &OpenAIGatewayService{rateLimitService: rateLimits}
	rateLimits.SetAccountRuntimeBlocker(svc)
	account := &Account{ID: 431, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	headers := http.Header{}
	headers.Set("x-codex-primary-used-percent", "100")
	headers.Set("x-codex-primary-reset-after-seconds", "604800")
	headers.Set("x-codex-primary-window-minutes", "10080")
	payload := []byte(`{"type":"error","error":{"type":"rate_limit_error","code":"rate_limit_exceeded"}}`)

	svc.persistOpenAIWSRateLimitSignal(context.Background(), account, headers, payload, "rate_limit_exceeded", "rate_limit_error", "quota exhausted", "gpt-5.3-codex-spark")

	// Spark OAuth 保留握手 quota 头，但仅写入 Spark 模型级冷却，不阻塞整个账号。
	require.Equal(t, 1, repo.setModelRateLimitCalls)
	require.Equal(t, "gpt-5.3-codex-spark", repo.lastModelRateLimitKey)
	require.Greater(t, time.Until(repo.lastModelRateLimitTill), 6*24*time.Hour)
	require.Zero(t, repo.rateLimitCalls)
	require.False(t, svc.isOpenAIAccountRuntimeBlocked(account))
}

func TestOAuth429_BlocksImmediatelyWhenSevenDayQuotaExhausted(t *testing.T) {
	repo := &openAI429ModelRateLimitRepo{}
	rateLimits := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
	svc := &OpenAIGatewayService{rateLimitService: rateLimits}
	rateLimits.SetAccountRuntimeBlocker(svc)
	account := &Account{ID: 423, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	headers := http.Header{}
	headers.Set("x-codex-primary-used-percent", "100")
	headers.Set("x-codex-primary-reset-after-seconds", "604800")
	headers.Set("x-codex-primary-window-minutes", "10080")
	headers.Set("x-codex-secondary-used-percent", "20")
	headers.Set("x-codex-secondary-reset-after-seconds", "3600")
	headers.Set("x-codex-secondary-window-minutes", "300")

	shouldDisable := svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusTooManyRequests, headers, []byte(`{"error":{"type":"rate_limit_error","code":"rate_limit_exceeded"}}`))

	require.False(t, shouldDisable)
	require.True(t, svc.isOpenAIAccountRuntimeBlocked(account))
	require.Equal(t, 1, repo.rateLimitCalls)
	require.Greater(t, time.Until(repo.lastRateLimitReset), 6*24*time.Hour)
	require.False(t, svc.ShouldRetryOpenAIOAuth429(account, headers, nil))
}

func TestOAuth429_RetriesWhenTransientAndClearsRetryWindowWhenFallbackDisabled(t *testing.T) {
	repo := &openAI429ModelRateLimitRepo{}
	settingRepo := newMockSettingRepo()
	settingRepo.data[SettingKeyRateLimit429CooldownSettings] = `{"enabled":false,"cooldown_seconds":12}`
	rateLimits := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
	rateLimits.SetSettingService(NewSettingService(settingRepo, &config.Config{}))
	svc := &OpenAIGatewayService{rateLimitService: rateLimits}
	rateLimits.SetAccountRuntimeBlocker(svc)
	account := &Account{ID: 424, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	headers := http.Header{"Retry-After": []string{"1"}}

	require.True(t, svc.ShouldRetryOpenAIOAuth429(account, headers, []byte(`{"error":{"type":"rate_limit_error","message":"try again"}}`)))
	require.False(t, svc.isOpenAIAccountRuntimeBlocked(account))

	// Expire retry window: disabled fallback must clear retry started marker without blocking.
	svc.openaiOAuth429RetryStartedAt.Store(account.ID, time.Now().Add(-openAIOAuth429RetryWindow-time.Second))
	svc.markOpenAIOAuth429RateLimited(context.Background(), account, headers, []byte(`{"detail":"Rate limit exceeded"}`))
	require.False(t, svc.isOpenAIAccountRuntimeBlocked(account))
	_, hasRetryMarker := svc.openaiOAuth429RetryStartedAt.Load(account.ID)
	require.False(t, hasRetryMarker)
	require.Zero(t, repo.rateLimitCalls)
}

func TestOpenAI429_SparkModelIsolationAndStreamHeaders(t *testing.T) {
	t.Run("spark_quota_only_blocks_spark_model", func(t *testing.T) {
		repo := &openAI429ModelRateLimitRepo{}
		rateLimits := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
		svc := &OpenAIGatewayService{rateLimitService: rateLimits}
		rateLimits.SetAccountRuntimeBlocker(svc)
		account := &Account{ID: 435, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
		headers := http.Header{}
		headers.Set("x-codex-primary-used-percent", "100")
		headers.Set("x-codex-primary-reset-after-seconds", "604800")
		headers.Set("x-codex-primary-window-minutes", "10080")

		disabled := svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusTooManyRequests, headers,
			[]byte(`{"error":{"type":"rate_limit_error","code":"rate_limit_exceeded"}}`), "gpt-5.3-codex-spark")
		require.False(t, disabled)
		require.False(t, svc.isOpenAIAccountRuntimeBlocked(account))
		require.Zero(t, repo.rateLimitCalls)
		require.Equal(t, 1, repo.setModelRateLimitCalls)
		require.Equal(t, "gpt-5.3-codex-spark", repo.lastModelRateLimitKey)
		require.Greater(t, time.Until(repo.lastModelRateLimitTill), 6*24*time.Hour)
	})

	t.Run("spark_transient_uses_short_fallback", func(t *testing.T) {
		repo := &openAI429ModelRateLimitRepo{}
		rateLimits := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
		svc := &OpenAIGatewayService{rateLimitService: rateLimits}
		rateLimits.SetAccountRuntimeBlocker(svc)
		account := &Account{ID: 436, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
		headers := http.Header{}
		headers.Set("x-codex-primary-used-percent", "37")
		headers.Set("x-codex-primary-reset-after-seconds", "604800")
		headers.Set("x-codex-primary-window-minutes", "10080")

		svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusTooManyRequests, headers,
			[]byte(`{"error":{"type":"rate_limit_error","code":"rate_limit_exceeded"}}`), "gpt-5.3-codex-spark")
		require.Equal(t, 1, repo.setModelRateLimitCalls)
		require.Less(t, time.Until(repo.lastModelRateLimitTill), time.Minute)
		require.Greater(t, time.Until(repo.lastModelRateLimitTill), time.Second)
	})

	t.Run("stream_429_clears_ordinary_headers_and_keeps_spark_headers", func(t *testing.T) {
		headers := http.Header{}
		headers.Set("x-codex-primary-used-percent", "100")
		headers.Set("x-codex-primary-reset-after-seconds", "604800")
		headers.Set("x-codex-primary-window-minutes", "10080")
		payload := []byte(`{"type":"error","error":{"type":"rate_limit_error","code":"rate_limit_exceeded"}}`)

		repoOrd := &openAI429ModelRateLimitRepo{}
		rlOrd := NewRateLimitService(repoOrd, nil, &config.Config{}, nil, nil)
		svcOrd := &OpenAIGatewayService{rateLimitService: rlOrd}
		rlOrd.SetAccountRuntimeBlocker(svcOrd)
		accOrd := &Account{ID: 437, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
		status, _ := svcOrd.handleOpenAIStreamTerminalAccountSideEffects(nil, accOrd, payload, "rate limit", headers, "gpt-5.4")
		require.Equal(t, http.StatusTooManyRequests, status)
		require.False(t, svcOrd.isOpenAIAccountRuntimeBlocked(accOrd), "ordinary stream 429 must clear HTTP-200 quota headers")
		require.Zero(t, repoOrd.rateLimitCalls)

		repoSpark := &openAI429ModelRateLimitRepo{}
		rlSpark := NewRateLimitService(repoSpark, nil, &config.Config{}, nil, nil)
		svcSpark := &OpenAIGatewayService{rateLimitService: rlSpark}
		rlSpark.SetAccountRuntimeBlocker(svcSpark)
		accSpark := &Account{ID: 438, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
		failoverErr := svcSpark.newOpenAIStreamFailoverErrorWithModel(nil, accSpark, false, "", payload, "quota exhausted", "gpt-5.3-codex-spark", headers)
		require.Equal(t, http.StatusTooManyRequests, failoverErr.StatusCode)
		require.Zero(t, repoSpark.rateLimitCalls)
		require.Equal(t, 1, repoSpark.setModelRateLimitCalls)
		require.Equal(t, "gpt-5.3-codex-spark", repoSpark.lastModelRateLimitKey)
		require.False(t, svcSpark.isOpenAIAccountRuntimeBlocked(accSpark))
	})

	t.Run("spark_shadow_skipped_by_global_fastpath", func(t *testing.T) {
		svc := &OpenAIGatewayService{}
		parentID := int64(900)
		shadow := &Account{ID: 439, Platform: PlatformOpenAI, Type: AccountTypeOAuth, ParentAccountID: &parentID}
		headers := http.Header{}
		headers.Set("x-codex-primary-used-percent", "100")
		headers.Set("x-codex-primary-reset-after-seconds", "3600")
		headers.Set("x-codex-primary-window-minutes", "300")
		svc.markOpenAIOAuth429RateLimited(context.Background(), shadow, headers, nil)
		require.False(t, svc.isOpenAIAccountRuntimeBlocked(shadow))
	})
}

func TestOpenAIWSDialHTTP429KeepsHandshakeQuotaHeaders(t *testing.T) {
	repo := &openAI429ModelRateLimitRepo{}
	rateLimits := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
	svc := &OpenAIGatewayService{rateLimitService: rateLimits}
	rateLimits.SetAccountRuntimeBlocker(svc)
	account := &Account{ID: 432, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	headers := http.Header{}
	headers.Set("x-codex-primary-used-percent", "100")
	headers.Set("x-codex-primary-reset-after-seconds", "604800")
	headers.Set("x-codex-primary-window-minutes", "10080")

	// AC105：普通 OAuth 429 的同号重试窗口内不落持久限流；耗尽后再按现有
	// 账号级 quota 重置时间持久化。先过期窗口以验证持久化路径仍保留握手响应头。
	svc.openaiOAuth429RetryStartedAt.Store(account.ID, time.Now().Add(-openAIOAuth429RetryWindow-time.Second))
	// 实际拨号 HTTP 429 没有语义错误体（nil responseBody），必须保留握手响应头。
	svc.persistOpenAIWSRateLimitSignal(context.Background(), account, headers, nil, "rate_limit_exceeded", "rate_limit_error", "rate limit exceeded", "gpt-5.3-codex")

	require.Equal(t, 1, repo.rateLimitCalls)
	require.Greater(t, time.Until(repo.lastRateLimitReset), 6*24*time.Hour)
}

func TestOpenAI429FastPath_OpenCodeGoUsageLimitUsesMessageResetDuration(t *testing.T) {
	repo := &rateLimit429AccountRepoStub{}
	rateLimitService := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
	svc := &OpenAIGatewayService{rateLimitService: rateLimitService}
	rateLimitService.SetAccountRuntimeBlocker(svc)
	account := &Account{ID: 44, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	body := []byte(`{"type":"error","error":{"type":"GoUsageLimitError","message":"5-hour usage limit reached. Resets in 4hr 59min. To continue using this model now, enable usage from your available balance: https://opencode.ai/workspace/wrk_test/go"},"metadata":{"workspace":"wrk_test","limitName":"5 hour"}}`)

	before := time.Now()
	shouldDisable := svc.handleOpenAIAccountUpstreamError(
		context.Background(),
		account,
		http.StatusTooManyRequests,
		http.Header{},
		body,
	)
	after := time.Now()

	require.False(t, shouldDisable)
	require.Equal(t, 1, repo.rateLimitCalls)
	require.Equal(t, account.ID, repo.lastRateLimitID)
	expectedResetAfter := 4*time.Hour + 59*time.Minute
	require.False(t, repo.lastRateLimitReset.Before(before.Add(expectedResetAfter-time.Second)))
	require.False(t, repo.lastRateLimitReset.After(after.Add(expectedResetAfter)))
	require.True(t, svc.isOpenAIAccountRuntimeBlocked(account))
}
