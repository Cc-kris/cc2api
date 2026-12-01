//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// T07 / AC13 dispatch-to-recovery chain. The ledger already pins each link in
// isolation: a 429 arms one durably stored cooldown generation, the runtime
// scheduling block expires, a headerless success offers the exact observed
// generation to the CAS, and a stale offer must not clear a newer generation.
// What was still missing is the joint walk through the real non-stream
// Responses dispatch: 429 -> expiry -> headerless 200 -> exact generation
// cleared and read back schedulable, with no empty snapshot write, no re-arm,
// and no shared-snapshot mutation. Synthetic transport and fixtures only; the
// fake clock keeps the cooldown boundary real without sleeping wall time.

type t07DispatchChainUpstream struct {
	mu         sync.Mutex
	calls      int
	resetDelay time.Duration
}

func (u *t07DispatchChainUpstream) Do(_ *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.calls++
	if u.calls == 1 {
		// An exhausted requests window with a future authoritative reset: the
		// shape that persists a real generation instead of the fallback cooldown.
		return &http.Response{
			StatusCode: http.StatusTooManyRequests,
			Header: http.Header{
				"Content-Type":                   []string{"application/json"},
				"X-Ratelimit-Limit-Requests":     []string{"10"},
				"X-Ratelimit-Remaining-Requests": []string{"0"},
				"X-Ratelimit-Reset-Requests":     []string{strconv.FormatInt(int64(u.resetDelay/time.Second), 10)},
			},
			Body: io.NopCloser(strings.NewReader(`{"error":{"message":"fixture-only oauth 429"}}`)),
		}, nil
	}
	// The post-expiry success carries no quota headers at all; it is recovery
	// evidence only and must not replace the stored informative snapshot.
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(headerlessGrokResponseBody)),
	}, nil
}

func (u *t07DispatchChainUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

// t07DispatchChainRepo stores one account row and applies the observed-generation
// CAS the way the repository does: only the exact pair clears; anything else is
// a no-op that leaves the newer generation intact.
type t07DispatchChainRepo struct {
	*grokQuotaAccountRepo
	mu             sync.Mutex
	row            *Account
	persisted      bool
	limitedAt      time.Time
	resetAt        time.Time
	rateLimitCalls int
	clearCalls     int
	clearApplied   int
	observedLimit  time.Time
	observedReset  time.Time
	snapshotWrites int
}

func newT07DispatchChainRepo(account *Account) *t07DispatchChainRepo {
	return &t07DispatchChainRepo{
		grokQuotaAccountRepo: &grokQuotaAccountRepo{
			mockAccountRepoForPlatform: &mockAccountRepoForPlatform{
				accountsByID: map[int64]*Account{account.ID: account},
			},
		},
		row: account,
	}
}

// GetByID models the scheduler reading the durable row before dispatch.
func (r *t07DispatchChainRepo) GetByID(_ context.Context, _ int64) (*Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	row := *r.row
	if r.persisted {
		limited, reset := r.limitedAt, r.resetAt
		row.RateLimitedAt = &limited
		row.RateLimitResetAt = &reset
	}
	return &row, nil
}

func (r *t07DispatchChainRepo) SetRateLimited(_ context.Context, _ int64, resetAt time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rateLimitCalls++
	r.persisted = true
	r.limitedAt = time.Now()
	r.resetAt = resetAt
	return nil
}

func (r *t07DispatchChainRepo) SetRateLimitedIfLater(ctx context.Context, id int64, resetAt time.Time) error {
	return r.SetRateLimited(ctx, id, resetAt)
}

func (r *t07DispatchChainRepo) ClearRateLimitIfObserved(_ context.Context, _ int64, observedLimitedAt, observedResetAt time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.clearCalls++
	r.observedLimit, r.observedReset = observedLimitedAt, observedResetAt
	if !r.persisted || !observedLimitedAt.Equal(r.limitedAt) || !observedResetAt.Equal(r.resetAt) {
		return false, nil
	}
	r.persisted = false
	r.limitedAt, r.resetAt = time.Time{}, time.Time{}
	r.row.RateLimitedAt, r.row.RateLimitResetAt = nil, nil
	r.clearApplied++
	return true, nil
}

func (r *t07DispatchChainRepo) UpdateExtra(ctx context.Context, id int64, updates map[string]any) error {
	r.mu.Lock()
	r.snapshotWrites++
	r.mu.Unlock()
	return r.grokQuotaAccountRepo.UpdateExtra(ctx, id, updates)
}

type t07DispatchChainState struct {
	persisted      bool
	limitedAt      time.Time
	resetAt        time.Time
	observedLimit  time.Time
	observedReset  time.Time
	rateLimitCalls int
	clearCalls     int
	clearApplied   int
	snapshotWrites int
}

func (r *t07DispatchChainRepo) snapshot() t07DispatchChainState {
	r.mu.Lock()
	defer r.mu.Unlock()
	return t07DispatchChainState{
		persisted:      r.persisted,
		limitedAt:      r.limitedAt,
		resetAt:        r.resetAt,
		observedLimit:  r.observedLimit,
		observedReset:  r.observedReset,
		rateLimitCalls: r.rateLimitCalls,
		clearCalls:     r.clearCalls,
		clearApplied:   r.clearApplied,
		snapshotWrites: r.snapshotWrites,
	}
}

func newT07DispatchChainService(repo *t07DispatchChainRepo, upstream *t07DispatchChainUpstream) *OpenAIGatewayService {
	return &OpenAIGatewayService{
		httpUpstream:      upstream,
		grokTokenProvider: NewGrokTokenProvider(repo, nil),
		accountRepo:       repo,
	}
}

func newT07DispatchChainContext(body []byte) (*gin.Context, *httptest.ResponseRecorder) {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set("api_key", &APIKey{ID: 5707})
	return c, recorder
}

func TestT07AC13DispatchToRecoveryChainClearsOnlyExpiredGeneration(t *testing.T) {
	gin.SetMode(gin.TestMode)
	synctest.Test(t, func(t *testing.T) {
		const accountID int64 = 5707
		body := []byte(`{"model":"grok","input":"ac13 chain","stream":false}`)

		account := healthyGrokOAuthGatewayTestAccount(accountID, "access-token")
		repo := newT07DispatchChainRepo(account)
		start := time.Now()
		// The exhausted window reports its reset as a relative duration, the shape
		// xAI actually sends; the fake clock makes it land on an exact boundary.
		upstream := &t07DispatchChainUpstream{resetDelay: time.Minute}
		resetAt := start.Add(time.Minute)
		svc := newT07DispatchChainService(repo, upstream)

		// 1) Actual dispatch: the upstream 429 must arm exactly one durable
		// generation, block scheduling until that boundary, and fail over.
		c, recorder := newT07DispatchChainContext(body)
		result, err := svc.forwardGrokResponses(context.Background(), c, account, body, "grok", false, start)
		require.Nil(t, result)
		var failover *UpstreamFailoverError
		require.ErrorAs(t, err, &failover)
		require.Equal(t, http.StatusTooManyRequests, failover.StatusCode)
		require.Zero(t, recorder.Body.Len(), "a 429 must not commit a client response")

		armed := repo.snapshot()
		require.True(t, armed.persisted, "the 429 must store the observed generation")
		require.Equal(t, 1, armed.rateLimitCalls)
		require.True(t, resetAt.Equal(armed.resetAt), "the authoritative window reset is stored verbatim: got %s want %s", armed.resetAt, resetAt)
		require.WithinDuration(t, start, armed.limitedAt, time.Second)
		require.Equal(t, 1, armed.snapshotWrites, "the 429 stores its quota snapshot once")
		require.Zero(t, armed.clearApplied)
		require.True(t, svc.isOpenAIAccountRuntimeBlocked(account), "the account must leave the schedulable set until the reset")

		// 2) Expiry: at the authoritative boundary the runtime block is released
		// and the row read by the scheduler is eligible again while still carrying
		// the generation the next dispatch is about to observe.
		time.Sleep(resetAt.Sub(time.Now()) + time.Second)
		require.False(t, svc.isOpenAIAccountRuntimeBlocked(account), "the cooldown must end at its own reset boundary")
		reloaded, err := repo.GetByID(context.Background(), accountID)
		require.NoError(t, err)
		require.NotNil(t, reloaded.RateLimitedAt, "the stored generation is what the next dispatch observes")
		require.NotNil(t, reloaded.RateLimitResetAt)
		require.True(t, reloaded.IsSchedulable(), "after expiry the schedule read is eligible while the generation remains")

		// 3) Next dispatch succeeds without any quota headers. Only the exact
		// generation it loaded may be cleared; the response still reaches the client.
		c2, recorder2 := newT07DispatchChainContext(body)
		result2, err := svc.forwardGrokResponses(context.Background(), c2, reloaded, body, "grok", false, time.Now())
		require.NoError(t, err)
		require.NotNil(t, result2)
		require.Equal(t, "resp_grok_headerless", result2.ResponseID)
		require.Equal(t, http.StatusOK, recorder2.Code)
		require.Equal(t, 2, upstream.calls, "the recovery request is a real second dispatch")

		// 4) Old generation cleared and read state: the row is schedulable with no
		// cooldown, no empty snapshot overwrite happened, nothing re-armed, and the
		// dispatch account's shared snapshot was not mutated in place.
		recovered := repo.snapshot()
		require.False(t, recovered.persisted, "the expired observed generation must be cleared")
		require.Equal(t, 1, recovered.rateLimitCalls, "a headerless success must not re-arm a cooldown")
		require.Equal(t, 1, recovered.clearCalls, "the success offers the observed generation to the CAS exactly once")
		require.Equal(t, 1, recovered.clearApplied)
		require.Equal(t, armed.snapshotWrites, recovered.snapshotWrites, "a headerless success must not write an empty snapshot")
		require.True(t, armed.resetAt.Equal(recovered.observedReset), "the CAS observed exactly the expiry generation")
		require.True(t, armed.limitedAt.Equal(recovered.observedLimit))
		require.NotNil(t, reloaded.RateLimitResetAt, "the dispatch snapshot keeps the generation it loaded")
		require.True(t, resetAt.Equal(*reloaded.RateLimitResetAt))
		require.NotNil(t, reloaded.RateLimitedAt)

		// The read-back row no longer carries the generation and is schedulable.
		final, err := repo.GetByID(context.Background(), accountID)
		require.NoError(t, err)
		require.Nil(t, final.RateLimitedAt)
		require.Nil(t, final.RateLimitResetAt)
		require.True(t, final.IsSchedulable())

		// A late writer that still holds the cleared generation cannot clear again.
		applied, err := repo.ClearRateLimitIfObserved(context.Background(), accountID, armed.limitedAt, armed.resetAt)
		require.NoError(t, err)
		require.False(t, applied, "the cleared generation is no longer the stored one")
	})
}
