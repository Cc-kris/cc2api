//go:build unit

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type oauthApplyRepository struct {
	accountRepoStub
	calls       int
	credentials map[string]any
	extra       map[string]any
	saveErr     error
}

func (r *oauthApplyRepository) SaveOAuthCredentials(_ context.Context, _ *Account, credentials, extra map[string]any, invalidate func() error) error {
	r.calls++
	r.credentials = cloneCredentials(credentials)
	r.extra = shallowCopyMap(extra)
	if invalidate != nil {
		if err := invalidate(); err != nil {
			return err
		}
	}
	return r.saveErr
}

type oauthApplyCache struct {
	calls int
	err   error
}

func (c *oauthApplyCache) InvalidateToken(context.Context, *Account) error { return nil }
func (c *oauthApplyCache) InvalidateTokenStrict(context.Context, *Account) error {
	c.calls++
	return c.err
}

type oauthApplyRuntimeBlocker struct{ cleared []int64 }

func (*oauthApplyRuntimeBlocker) BlockAccountScheduling(*Account, time.Time, string) {}
func (b *oauthApplyRuntimeBlocker) ClearAccountSchedulingBlock(id int64) {
	b.cleared = append(b.cleared, id)
}

func TestEffectiveOpenAIPlanType_OnlyOpenAIUserOAuthUsesOverride(t *testing.T) {
	tests := []struct {
		name    string
		account *Account
		want    string
	}{
		{
			name: "manual override wins",
			account: &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth,
				Credentials: map[string]any{"plan_type": "enterprise"},
				Extra:       map[string]any{"plan_type": " PRO "}},
			want: "pro",
		},
		{
			name: "provider value fallback",
			account: &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth,
				Credentials: map[string]any{"plan_type": "TEAM"}},
			want: "team",
		},
		{
			name: "PAT excluded",
			account: &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth,
				Credentials: map[string]any{"openai_auth_mode": OpenAIAuthModePersonalAccessToken, "plan_type": "pro"},
				Extra:       map[string]any{"plan_type": "team"}},
		},
		{
			name: "agent identity excluded",
			account: &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth,
				Credentials: map[string]any{"auth_mode": OpenAIAuthModeAgentIdentity, "plan_type": "pro"},
				Extra:       map[string]any{"plan_type": "team"}},
		},
		{
			name: "non OpenAI excluded",
			account: &Account{Platform: PlatformAnthropic, Type: AccountTypeOAuth,
				Credentials: map[string]any{"plan_type": "pro"}, Extra: map[string]any{"plan_type": "team"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, tt.account.EffectiveOpenAIPlanType())
		})
	}
}

func TestNormalizePlanOverride_RejectsUnsupportedAccountsAndValues(t *testing.T) {
	tests := []struct {
		name    string
		account *Account
	}{
		{name: "API key", account: &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Extra: map[string]any{"plan_type": "pro"}}},
		{name: "PAT", account: &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{"openai_auth_mode": OpenAIAuthModePersonalAccessToken}, Extra: map[string]any{"plan_type": "pro"}}},
		{name: "Agent Identity", account: &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{"auth_mode": OpenAIAuthModeAgentIdentity}, Extra: map[string]any{"plan_type": "pro"}}},
		{name: "Anthropic", account: &Account{Platform: PlatformAnthropic, Type: AccountTypeOAuth, Extra: map[string]any{"plan_type": "pro"}}},
		{name: "invalid value", account: &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth, Extra: map[string]any{"plan_type": "unknown"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Error(t, normalizePlanOverride(tt.account))
		})
	}
}

func TestApplyOAuthCredentials_MergesAllowedFieldsAndInvalidatesStrictly(t *testing.T) {
	account := &Account{
		ID:          91,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Status:      StatusError,
		Schedulable: false,
		Credentials: map[string]any{
			"access_token": "old-access", "refresh_token": "old-refresh", "client_id": "client",
		},
		Extra: map[string]any{"privacy_mode": "disabled", "model_mapping": map[string]any{"gpt-5": "gpt-5.1"}},
	}
	repo := &oauthApplyRepository{}
	cache := &oauthApplyCache{}
	blocker := &oauthApplyRuntimeBlocker{}
	svc := &adminServiceImpl{accountRepo: repo, runtimeBlocker: blocker}

	err := svc.ApplyOAuthCredentials(context.Background(), account, map[string]any{
		"access_token": " new-access ", "email": " user@example.test ", "ignored": "drop-me",
		"plan_type": "business",
	}, map[string]any{"plan_type": " PRO ", "email": " user@example.test ", "privacy_mode": "enabled"}, cache)

	require.NoError(t, err)
	require.Equal(t, 1, repo.calls)
	require.Equal(t, 1, cache.calls)
	require.Equal(t, []int64{account.ID}, blocker.cleared)
	require.Equal(t, "new-access", repo.credentials["access_token"])
	require.Equal(t, "old-refresh", repo.credentials["refresh_token"])
	require.Equal(t, "client", repo.credentials["client_id"])
	require.NotContains(t, repo.credentials, "ignored")
	require.NotContains(t, repo.credentials, "plan_type")
	require.Equal(t, map[string]any{"plan_type": "pro", "email": "user@example.test"}, repo.extra)
	require.False(t, account.Schedulable, "the service must not change durable pause state")
}

func TestApplyOAuthCredentials_RejectsMissingAccessTokenAndUnsupportedAccount(t *testing.T) {
	repo := &oauthApplyRepository{}
	svc := &adminServiceImpl{accountRepo: repo}
	cache := &oauthApplyCache{}

	err := svc.ApplyOAuthCredentials(context.Background(), &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}, map[string]any{"refresh_token": "new-refresh"}, nil, cache)
	require.Error(t, err)
	require.Zero(t, repo.calls)

	for _, account := range []*Account{
		{Platform: PlatformOpenAI, Type: AccountTypeAPIKey},
		{Platform: PlatformOpenAI, Type: AccountTypeSetupToken},
		{Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{"auth_mode": OpenAIAuthModePersonalAccessToken}},
		{Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{"auth_mode": OpenAIAuthModeAgentIdentity}},
		{Platform: PlatformAnthropic, Type: AccountTypeAPIKey},
		{Platform: PlatformAnthropic, Type: "cookie"},
		{Platform: PlatformGemini, Type: AccountTypeOAuth},
		{Platform: PlatformAntigravity, Type: AccountTypeOAuth},
	} {
		err = svc.ApplyOAuthCredentials(context.Background(), account, map[string]any{"access_token": "new-access"}, nil, cache)
		require.Error(t, err, "%s/%s", account.Platform, account.Type)
	}
	require.Zero(t, repo.calls)
	require.Zero(t, cache.calls)
}

func TestApplyOAuthCredentials_ClaudeCookieExchange(t *testing.T) {
	for _, kind := range []string{AccountTypeOAuth, AccountTypeSetupToken} {
		t.Run(kind, func(t *testing.T) {
			account := &Account{ID: 93, Platform: PlatformAnthropic, Type: kind, Credentials: map[string]any{
				"access_token": "old", "refresh_token": "keep", "intercept_warmup_requests": true,
			}}
			repo := &oauthApplyRepository{}
			cache := &geminiTokenCacheStub{}
			svc := &adminServiceImpl{accountRepo: repo}
			err := svc.ApplyOAuthCredentials(context.Background(), account, map[string]any{
				"access_token": " new ", "refresh_token": " ", "token_type": "Bearer", "scope": "user:inference",
				"expires_in": float64(3600), "expires_at": "1900000000", "org_uuid": "org", "account_uuid": "acct", "email_address": "a@example.test",
				"cookie": "raw-cookie", "session_key": "raw-key", "chatgpt_account_id": "other", "intercept_warmup_requests": false,
			}, map[string]any{"org_uuid": "org", "account_uuid": "acct", "email_address": "a@example.test", "privacy_mode": "overwrite"}, NewCompositeTokenCacheInvalidator(cache))
			require.NoError(t, err)
			require.Equal(t, []string{ClaudeTokenCacheKey(account)}, cache.deletedKeys)
			require.Positive(t, repo.credentials["_token_version"])
			delete(repo.credentials, "_token_version")
			require.Equal(t, map[string]any{
				"access_token": "new", "refresh_token": "keep", "token_type": "Bearer", "scope": "user:inference",
				"expires_in": float64(3600), "expires_at": "1900000000", "org_uuid": "org", "account_uuid": "acct", "email_address": "a@example.test",
				"intercept_warmup_requests": true,
			}, repo.credentials)
			require.Equal(t, map[string]any{"org_uuid": "org", "account_uuid": "acct", "email_address": "a@example.test"}, repo.extra)
		})
	}
}

func TestApplyOAuthCredentials_StrictCacheFailureDoesNotClearRuntimeBlock(t *testing.T) {
	repo := &oauthApplyRepository{}
	cache := &oauthApplyCache{err: errors.New("cache backend details")}
	blocker := &oauthApplyRuntimeBlocker{}
	svc := &adminServiceImpl{accountRepo: repo, runtimeBlocker: blocker}
	account := &Account{ID: 92, Platform: PlatformAnthropic, Type: AccountTypeOAuth, Credentials: map[string]any{"refresh_token": "old"}}

	err := svc.ApplyOAuthCredentials(context.Background(), account, map[string]any{"access_token": "new-access"}, nil, cache)

	require.ErrorIs(t, err, errOAuthCache)
	require.Empty(t, blocker.cleared)
	require.Equal(t, 1, repo.calls)
}

func TestApplyOAuthCredentials_SaveFailureDoesNotClearRuntimeBlock(t *testing.T) {
	repo := &oauthApplyRepository{saveErr: errors.New("database details")}
	cache := &oauthApplyCache{}
	blocker := &oauthApplyRuntimeBlocker{}
	svc := &adminServiceImpl{accountRepo: repo, runtimeBlocker: blocker}
	account := &Account{ID: 94, Platform: PlatformOpenAI, Type: AccountTypeOAuth}

	err := svc.ApplyOAuthCredentials(context.Background(), account, map[string]any{"access_token": "new-access"}, nil, cache)

	require.Error(t, err)
	require.Equal(t, 1, repo.calls)
	require.Equal(t, 1, cache.calls)
	require.Empty(t, blocker.cleared)
}

func TestApplyOAuthCredentials_RequiresStrictCacheInvalidator(t *testing.T) {
	repo := &oauthApplyRepository{}
	svc := &adminServiceImpl{accountRepo: repo}
	account := &Account{ID: 93, Platform: PlatformOpenAI, Type: AccountTypeOAuth}

	err := svc.ApplyOAuthCredentials(context.Background(), account, map[string]any{"access_token": "new-access"}, nil, &tokenCacheInvalidatorStub{})

	require.ErrorIs(t, err, errOAuthCache)
	require.Zero(t, repo.calls)
}

func TestRefreshFailureSummaryDoesNotIncludeProviderText(t *testing.T) {
	secret := "refresh-secret-123"
	body := "provider returned " + secret + " and access_token=access-secret"
	got := RefreshFailureSummary(errors.New(body))
	require.NotContains(t, got, secret)
	require.NotContains(t, got, "access-secret")
	require.Equal(t, "token refresh failed; retry or reauthorize the account", got)
}
