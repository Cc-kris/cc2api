//go:build unit

package service

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

func TestSingleAntigravityProbe_LazilyEvaluatedOnce(t *testing.T) {
	calls := 0
	ctx := WithSingleAccountRetryProbe(context.Background(), func(context.Context) bool {
		calls++
		return true
	})
	require.Zero(t, calls, "probe must not run at mount time")

	require.True(t, isSingleAccountRetry(ctx))
	require.True(t, isSingleAccountRetry(ctx))
	require.Equal(t, 1, calls, "probe must execute at most once per request")
}

func TestSingleAntigravityProbe_FalseResult(t *testing.T) {
	ctx := WithSingleAccountRetryProbe(context.Background(), func(context.Context) bool { return false })
	require.False(t, isSingleAccountRetry(ctx))
}

func TestSingleAntigravityProbe_ExplicitFlagOverridesProbe(t *testing.T) {
	calls := 0
	probe := func(context.Context) bool {
		calls++
		return false
	}

	ctx := WithSingleAccountRetryProbe(context.Background(), probe)
	ctx = WithSingleAccountRetry(ctx, true, false)
	require.True(t, isSingleAccountRetry(ctx))

	legacy := context.WithValue(WithSingleAccountRetryProbe(context.Background(), probe), ctxkey.SingleAccountRetry, true)
	require.True(t, isSingleAccountRetry(legacy))

	explicitFalse := WithSingleAccountRetry(WithSingleAccountRetryProbe(context.Background(), func(context.Context) bool {
		calls++
		return true
	}), false, false)
	require.False(t, isSingleAccountRetry(explicitFalse))

	require.Zero(t, calls, "explicit SingleAccountRetry flag must win without invoking probe")
}

func TestSingleAntigravityProbe_IgnoresCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(WithSingleAccountRetryProbe(context.Background(), func(probeCtx context.Context) bool {
		return probeCtx.Err() == nil
	}))
	cancel()
	require.True(t, isSingleAccountRetry(ctx))
}

func TestSingleAntigravityProbe_SurvivesMetadataUpdates(t *testing.T) {
	ctx := WithSingleAccountRetryProbe(context.Background(), func(context.Context) bool { return true })
	ctx = WithAccountSwitchCount(ctx, 1, false)
	ctx = WithThinkingEnabled(ctx, true, false)
	require.True(t, isSingleAccountRetry(ctx))
}

type groupRecordingAccountRepo struct {
	*mockAccountRepoForPlatform
	groupIDs  []int64
	platforms []string
}

func (r *groupRecordingAccountRepo) ListSchedulableByGroupIDAndPlatform(ctx context.Context, groupID int64, platform string) ([]Account, error) {
	r.groupIDs = append(r.groupIDs, groupID)
	r.platforms = append(r.platforms, platform)
	return r.mockAccountRepoForPlatform.ListSchedulableByGroupIDAndPlatform(ctx, groupID, platform)
}

func (r *groupRecordingAccountRepo) ListSchedulableByGroupID(_ context.Context, _ int64) ([]Account, error) {
	var out []Account
	for _, acc := range r.accounts {
		if acc.IsSchedulable() {
			out = append(out, acc)
		}
	}
	return out, nil
}

func (r *groupRecordingAccountRepo) ListSchedulableByGroupIDAndPlatforms(_ context.Context, _ int64, platforms []string) ([]Account, error) {
	var out []Account
	for _, acc := range r.accounts {
		if slices.Contains(platforms, acc.Platform) && acc.IsSchedulable() {
			out = append(out, acc)
		}
	}
	return out, nil
}

func newSingleAntigravityProbeTestService(accounts ...Account) (*GatewayService, *groupRecordingAccountRepo) {
	repo := &groupRecordingAccountRepo{mockAccountRepoForPlatform: &mockAccountRepoForPlatform{accounts: accounts}}
	return &GatewayService{accountRepo: repo}, repo
}

func probeTestAccount(id int64, platform string) Account {
	return Account{ID: id, Platform: platform, Status: StatusActive, Schedulable: true}
}

func TestWithSingleAntigravityAccountGroupProbe_QueriesOnlyWhenRead(t *testing.T) {
	svc, repo := newSingleAntigravityProbeTestService(probeTestAccount(1, PlatformAntigravity))
	groupID := int64(42)

	ctx := svc.WithSingleAntigravityAccountGroupProbe(context.Background(), &groupID)
	require.Empty(t, repo.groupIDs, "mounting probe must not query accounts")

	require.True(t, isSingleAccountRetry(ctx))
	require.True(t, isSingleAccountRetry(ctx))
	require.Equal(t, []int64{42}, repo.groupIDs)
	require.Equal(t, []string{PlatformAntigravity}, repo.platforms)
}

func TestWithSingleAntigravityAccountGroupProbe_CapturesGroupIDByValue(t *testing.T) {
	svc, repo := newSingleAntigravityProbeTestService(probeTestAccount(1, PlatformAntigravity))
	groupID := int64(42)

	ctx := svc.WithSingleAntigravityAccountGroupProbe(context.Background(), &groupID)
	groupID = 99

	require.True(t, isSingleAccountRetry(ctx))
	require.Equal(t, []int64{42}, repo.groupIDs)
}

func TestWithSingleAntigravityAccountGroupProbe_CountsOnlyAntigravityAccounts(t *testing.T) {
	groupID := int64(42)
	tests := []struct {
		name     string
		accounts []Account
		want     bool
	}{
		{name: "no antigravity accounts", accounts: []Account{probeTestAccount(1, PlatformGemini)}, want: false},
		{name: "single antigravity account", accounts: []Account{probeTestAccount(1, PlatformAntigravity), probeTestAccount(2, PlatformGemini)}, want: true},
		{name: "two antigravity accounts", accounts: []Account{probeTestAccount(1, PlatformAntigravity), probeTestAccount(2, PlatformAntigravity)}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, _ := newSingleAntigravityProbeTestService(tt.accounts...)
			ctx := svc.WithSingleAntigravityAccountGroupProbe(context.Background(), &groupID)
			require.Equal(t, tt.want, isSingleAccountRetry(ctx))
		})
	}
}

func runRateLimitedPreCheckWithProbe(t *testing.T, single bool) (*antigravityRetryLoopResult, *recordingOKUpstream, error) {
	t.Helper()
	upstream := &recordingOKUpstream{}
	account := &Account{
		ID:          30,
		Type:        AccountTypeOAuth,
		Platform:    PlatformAntigravity,
		Schedulable: true,
		Status:      StatusActive,
		Concurrency: 1,
		Extra: map[string]any{
			modelRateLimitsKey: map[string]any{
				"claude-sonnet-4-5": map[string]any{
					"rate_limit_reset_at": time.Now().Add(30 * time.Second).Format(time.RFC3339),
				},
			},
		},
	}
	ctx := WithSingleAccountRetryProbe(context.Background(), func(context.Context) bool { return single })
	svc := &AntigravityGatewayService{}
	result, err := svc.antigravityRetryLoop(antigravityRetryLoopParams{
		ctx:            ctx,
		prefix:         "[test]",
		account:        account,
		accessToken:    "token",
		action:         "generateContent",
		body:           []byte(`{"input":"test"}`),
		httpUpstream:   upstream,
		requestedModel: "claude-sonnet-4-5",
		handleError: func(ctx context.Context, prefix string, account *Account, statusCode int, headers http.Header, body []byte, requestedModel string, groupID int64, sessionHash string, isStickySession bool) *handleModelRateLimitResult {
			return nil
		},
	})
	return result, upstream, err
}

func TestSingleAntigravityRetryLoop_PreCheck_SingleAccountSkipsRateLimit(t *testing.T) {
	result, upstream, err := runRateLimitedPreCheckWithProbe(t, true)

	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, result.resp)
	require.Equal(t, http.StatusOK, result.resp.StatusCode)
	require.Equal(t, 1, upstream.calls)
}

func TestSingleAntigravityRetryLoop_PreCheck_MultiAccountSwitchesOnRateLimit(t *testing.T) {
	result, upstream, err := runRateLimitedPreCheckWithProbe(t, false)

	require.Nil(t, result)
	var switchErr *AntigravityAccountSwitchError
	require.ErrorAs(t, err, &switchErr)
	require.Equal(t, "claude-sonnet-4-5", switchErr.RateLimitedModel)
	require.Zero(t, upstream.calls)
}

func TestSingleAntigravity_GetAvailableModels_GeminiUnmappedNativeWithMixedAntigravity(t *testing.T) {
	groupID := int64(44)

	t.Run("unmapped_native_gemini_plus_mixed_antigravity_returns_nil_for_upstream_discovery", func(t *testing.T) {
		svc, _ := newSingleAntigravityProbeTestService(
			Account{ID: 1, Platform: PlatformGemini, Status: StatusActive, Schedulable: true},
			Account{
				ID: 2, Platform: PlatformAntigravity, Status: StatusActive, Schedulable: true,
				Extra:       map[string]any{"mixed_scheduling": true},
				Credentials: map[string]any{"model_mapping": map[string]any{"gemini-2.5-pro": "gemini-2.5-pro", "gemini-custom": "gemini-2.5-pro"}},
			},
		)
		require.Nil(t, svc.GetAvailableModels(context.Background(), &groupID, PlatformGemini))
	})

	t.Run("mapped_native_gemini_plus_mixed_antigravity_returns_r29_union", func(t *testing.T) {
		svc, _ := newSingleAntigravityProbeTestService(
			Account{
				ID: 1, Platform: PlatformGemini, Status: StatusActive, Schedulable: true,
				Credentials: map[string]any{"model_mapping": map[string]any{"gemini-native-only": "gemini-2.5-pro"}},
			},
			Account{
				ID: 2, Platform: PlatformAntigravity, Status: StatusActive, Schedulable: true,
				Extra:       map[string]any{"mixed_scheduling": true},
				Credentials: map[string]any{"model_mapping": map[string]any{"gemini-mixed-ag": "gemini-2.5-pro"}},
			},
			Account{
				ID: 3, Platform: PlatformAntigravity, Status: StatusActive, Schedulable: true,
				Credentials: map[string]any{"model_mapping": map[string]any{"gemini-nonmixed-ag": "gemini-2.5-pro"}},
			},
		)
		models := svc.GetAvailableModels(context.Background(), &groupID, PlatformGemini)
		require.Contains(t, models, "gemini-native-only")
		require.Contains(t, models, "gemini-mixed-ag")
		require.NotContains(t, models, "gemini-nonmixed-ag")
		for _, m := range models {
			require.NotContains(t, m, "claude-", "antigravity claude models must not surface on gemini group")
		}
	})
}
