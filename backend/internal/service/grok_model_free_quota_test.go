//go:build unit

package service

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type grokModelQuotaRepoFixture struct {
	AccountRepository // deliberately panics if the handler tries an account-wide mutation
	calls             int
	id                int64
	model             string
	until             time.Time
}

func (r *grokModelQuotaRepoFixture) SetModelRateLimit(_ context.Context, id int64, model string, until time.Time) error {
	r.calls++
	r.id, r.model, r.until = id, model, until
	return nil
}

func TestGrokModelFreeQuotaScopeRequiresProviderModelAndFreeEvidence(t *testing.T) {
	for _, tt := range []struct{ body, model string }{
		{`{"error":{"message":"You've used all the included free usage for model grok-4.5. Usage resets over a rolling 24-hour window"}}`, "grok-4.5"},
		{`{"error":{"code":"subscription:free-usage-exhausted","model":"Grok-4.5-fast"}}`, "grok-4.5-fast"},
		{`{"error":{"message":"Free quota exhausted for this account"}}`, ""},
		{`{"error":{"message":"Rate limit exceeded for model grok-4.5"}}`, ""},
		{`{"error":{"message":"Insufficient credits for model grok-4.5"}}`, ""},
	} {
		require.Equal(t, tt.model, grokModelFreeQuotaScope(http.StatusTooManyRequests, []byte(tt.body)), tt.body)
	}
}

func TestHandleGrokModelFreeQuotaWritesOnlyModelCooldown(t *testing.T) {
	ctx := context.Background()
	repo := &grokModelQuotaRepoFixture{}
	svc := &OpenAIGatewayService{accountRepo: repo}
	account := &Account{ID: 36, Platform: PlatformGrok, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true}
	headers := http.Header{"Retry-After": []string{"120"}}
	body := []byte(`{"error":{"message":"You've used all the included free usage for model grok-4.5."}}`)
	started := time.Now()
	svc.handleGrokAccountUpstreamError(ctx, account, http.StatusTooManyRequests, headers, body)
	require.Equal(t, 1, repo.calls)
	require.Equal(t, account.ID, repo.id)
	require.Equal(t, "grok-4.5", repo.model)
	// AC78: a Retry-After below the 20m legal floor falls back to the 2h default.
	require.WithinDuration(t, started.Add(2*time.Hour), repo.until, time.Second)
	require.Nil(t, account.RateLimitResetAt)
	require.Nil(t, account.Extra)

	// The durable projection is consumed by the same scheduler predicate as
	// other model-scoped blocks. It leaves unrelated models available.
	account.Extra = map[string]any{modelRateLimitsKey: map[string]any{repo.model: map[string]any{
		"rate_limit_reset_at": repo.until.UTC().Format(time.RFC3339),
	}}}
	require.False(t, account.IsSchedulableForModelWithContext(ctx, "grok-4.5"))
	require.True(t, account.IsSchedulableForModelWithContext(ctx, "grok-4.5-fast"))

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	svc.handleGrokAccountUpstreamError(canceled, account, http.StatusTooManyRequests, headers, body)
	require.Equal(t, 1, repo.calls)
}
