//go:build unit

package service

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func ac78Now() time.Time {
	return time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
}

func isGrokModelQuotaBlocked(accountID int64, model string, now time.Time) bool {
	return !grokModelQuotaBlockUntil(accountID, model, now).IsZero()
}

func ac78ExtraWithBlock(model string, until time.Time) map[string]any {
	return map[string]any{modelRateLimitsKey: map[string]any{model: map[string]any{
		"rate_limit_reset_at": until.UTC().Format(time.RFC3339),
	}}}
}

// AC78: a model-scoped Free block defaults to 2h, is legal only in the
// 20m..6h band, and an authoritative upstream reset outside that band is
// replaced by the default instead of being copied verbatim.
func TestGrokModelFreeQuotaBlockUntilBounds(t *testing.T) {
	now := ac78Now()
	cases := []struct {
		name          string
		reset         time.Time
		authoritative bool
		want          time.Time
	}{
		{name: "no reset is default 2h", want: now.Add(2 * time.Hour)},
		{name: "non-authoritative reset is ignored", reset: now.Add(45 * time.Minute), want: now.Add(2 * time.Hour)},
		{name: "short retry-after is default 2h", reset: now.Add(2 * time.Minute), authoritative: true, want: now.Add(2 * time.Hour)},
		{name: "exactly 20m is default 2h", reset: now.Add(20 * time.Minute), authoritative: true, want: now.Add(2 * time.Hour)},
		{name: "just above 20m is kept", reset: now.Add(20*time.Minute + time.Second), authoritative: true, want: now.Add(20*time.Minute + time.Second)},
		{name: "45m is kept", reset: now.Add(45 * time.Minute), authoritative: true, want: now.Add(45 * time.Minute)},
		{name: "exactly 6h is kept", reset: now.Add(6 * time.Hour), authoritative: true, want: now.Add(6 * time.Hour)},
		{name: "above 6h is capped", reset: now.Add(7 * time.Hour), authoritative: true, want: now.Add(6 * time.Hour)},
		{name: "past reset is default 2h", reset: now.Add(-time.Minute), authoritative: true, want: now.Add(2 * time.Hour)},
		{name: "zero authoritative reset is default 2h", authoritative: true, want: now.Add(2 * time.Hour)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, grokModelFreeQuotaBlockUntil(now, tc.reset, tc.authoritative))
		})
	}
}

// AC78: the process-local account+model key is monotonic and never shortens a
// longer block, while sibling models keep their own key and expiry.
func TestGrokModelQuotaBlockStoreMonotonicSiblingAndExpiry(t *testing.T) {
	now := ac78Now()

	// Fresh key: the caller bounds the new observation to the default TTL.
	bounded := grokModelFreeQuotaBlockUntil(now, now.Add(time.Minute), true)
	require.Equal(t, now.Add(2*time.Hour), bounded)
	require.Equal(t, now.Add(2*time.Hour), markGrokModelQuotaBlock(78001, "grok-4.5", bounded, now))
	require.True(t, isGrokModelQuotaBlocked(78001, "grok-4.5", now))

	// A shorter block must not shorten the existing one.
	require.Equal(t, now.Add(2*time.Hour), markGrokModelQuotaBlock(78001, "grok-4.5", now.Add(30*time.Minute), now))
	require.Equal(t, now.Add(2*time.Hour), grokModelQuotaBlockUntil(78001, "grok-4.5", now))

	// Sibling model on the same account is untouched.
	require.False(t, isGrokModelQuotaBlocked(78001, "grok-4.5-fast", now))
	require.True(t, grokModelQuotaBlockUntil(78001, "grok-4.5-fast", now).IsZero())

	// A longer block extends the existing one.
	require.Equal(t, now.Add(5*time.Hour), markGrokModelQuotaBlock(78001, "grok-4.5", now.Add(5*time.Hour), now))
	require.Equal(t, now.Add(5*time.Hour), grokModelQuotaBlockUntil(78001, "grok-4.5", now))

	// Expiry releases the model and drops the entry.
	require.False(t, isGrokModelQuotaBlocked(78001, "grok-4.5", now.Add(5*time.Hour+time.Second)))
	require.True(t, grokModelQuotaBlockUntil(78001, "grok-4.5", now.Add(5*time.Hour+time.Second)).IsZero())

	// The store keeps the caller's effective until verbatim: bounding a new
	// observation happens in grokModelFreeQuotaBlockUntil, and an existing
	// durable block above 6h must not be shortened here.
	require.Equal(t, now.Add(2*time.Hour), markGrokModelQuotaBlock(78002, "grok-4.6", grokModelFreeQuotaBlockUntil(now, now.Add(time.Minute), true), now))
	require.Equal(t, now.Add(8*time.Hour), markGrokModelQuotaBlock(78003, "grok-4.6", now.Add(8*time.Hour), now))

	// Identifiers are normalized before keying (re-marked because the entry
	// above was dropped on expiry).
	require.Equal(t, now.Add(2*time.Hour), markGrokModelQuotaBlock(78001, "grok-4.5", grokModelFreeQuotaBlockUntil(now, now.Add(time.Minute), true), now))
	require.True(t, isGrokModelQuotaBlocked(78001, " GROK-4.5 ", now))
}

// AC78: an existing longer durable block wins over a newly observed shorter
// upstream reset.
func TestGrokModelFreeQuotaHandlerDoesNotShortenExistingLongerBlock(t *testing.T) {
	ctx := context.Background()
	// The persisted block predicate uses the wall clock, and its stored value has second precision.
	now := time.Now().UTC().Truncate(time.Second)
	t.Cleanup(func() { grokModelQuotaBlockUntil(78101, "grok-4.5", now.Add(6*time.Hour)) })
	repo := &grokModelQuotaRepoFixture{}
	svc := &OpenAIGatewayService{accountRepo: repo}
	account := &Account{
		ID: 78101, Platform: PlatformGrok, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true,
		Extra: ac78ExtraWithBlock("grok-4.5", now.Add(5*time.Hour)),
	}
	body := []byte(`{"error":{"message":"You've used all the included free usage for model grok-4.5."}}`)

	handled := svc.handleGrokModelFreeQuota(ctx, account, http.StatusTooManyRequests, http.Header{"Retry-After": []string{"2700"}}, body, now)
	require.True(t, handled)
	require.Equal(t, 1, repo.calls)
	require.Equal(t, account.ID, repo.id)
	require.Equal(t, "grok-4.5", repo.model)
	require.WithinDuration(t, now.Add(5*time.Hour), repo.until, time.Second)
}

// AC78: the process-local key also protects a longer block learned by another
// request in the same process even when the account snapshot is stale.
func TestGrokModelFreeQuotaHandlerKeepsProcessLocalLongerBlock(t *testing.T) {
	ctx := context.Background()
	now := ac78Now()
	repo := &grokModelQuotaRepoFixture{}
	svc := &OpenAIGatewayService{accountRepo: repo}
	account := &Account{ID: 78102, Platform: PlatformGrok, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true}
	body := []byte(`{"error":{"message":"You've used all the included free usage for model grok-4.5."}}`)

	require.Equal(t, now.Add(4*time.Hour), markGrokModelQuotaBlock(account.ID, "grok-4.5", now.Add(4*time.Hour), now))
	handled := svc.handleGrokModelFreeQuota(ctx, account, http.StatusTooManyRequests, nil, body, now)
	require.True(t, handled)
	require.WithinDuration(t, now.Add(4*time.Hour), repo.until, time.Second)
}

// AC78: a Free block names exactly one model; sibling models stay schedulable
// while the blocked model is rejected.
func TestGrokModelFreeQuotaHandlerBlocksOnlyNamedModel(t *testing.T) {
	ctx := context.Background()
	// The scheduler predicate reads the wall clock, so this case anchors on the
	// real current time rather than ac78Now().
	now := time.Now().UTC()
	repo := &grokModelQuotaRepoFixture{}
	svc := &OpenAIGatewayService{accountRepo: repo}
	account := &Account{ID: 78103, Platform: PlatformGrok, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true}
	body := []byte(`{"error":{"message":"You've used all the included free usage for model grok-4.5. Usage resets over a rolling 24-hour window"}}`)

	require.True(t, svc.handleGrokModelFreeQuota(ctx, account, http.StatusTooManyRequests, nil, body, now))
	require.Equal(t, "grok-4.5", repo.model)

	account.Extra = ac78ExtraWithBlock(repo.model, repo.until)
	require.False(t, account.IsSchedulableForModelWithContext(ctx, "grok-4.5"))
	require.True(t, account.IsSchedulableForModelWithContext(ctx, "grok-4.5-fast"))
	require.True(t, account.IsSchedulableForModelWithContext(ctx, "grok-4.6"))

	blocked, sibling := 0, 0
	for _, model := range []string{"grok-4.5", "grok-4.5-fast", "grok-4.6"} {
		account := grokFreeQuotaSelectionAccount(78104, 1, "free")
		account.Extra = ac78ExtraWithBlock("grok-4.5", repo.until)
		if account.IsSchedulableForModelWithContext(ctx, model) {
			sibling++
			continue
		}
		blocked++
	}
	require.Equal(t, 1, blocked)
	require.Equal(t, 2, sibling)
}

// AC78: non-Free billing failures still fall through to account-level policy,
// so the model-scoped handler must not claim them.
func TestGrokModelFreeQuotaHandlerLeavesUnscopedFailuresToAccountPolicy(t *testing.T) {
	ctx := context.Background()
	now := ac78Now()
	repo := &grokModelQuotaRepoFixture{}
	svc := &OpenAIGatewayService{accountRepo: repo}
	account := &Account{ID: 78105, Platform: PlatformGrok, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true}

	for _, body := range []string{
		`{"error":{"message":"Rate limit exceeded for model grok-4.5"}}`,
		`{"error":{"message":"Insufficient credits for model grok-4.5"}}`,
		`{"error":{"message":"You've used all the included free usage"}}`,
	} {
		require.False(t, svc.handleGrokModelFreeQuota(ctx, account, http.StatusTooManyRequests, nil, []byte(body), now), body)
	}
	require.Zero(t, repo.calls)

	// A non-Grok account never takes the Grok model block.
	openAI := &Account{ID: 78106, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true}
	require.False(t, svc.handleGrokModelFreeQuota(ctx, openAI, http.StatusTooManyRequests, nil,
		[]byte(`{"error":{"message":"You've used all the included free usage for model grok-4.5"}}`), now))
	require.Zero(t, repo.calls)
}
