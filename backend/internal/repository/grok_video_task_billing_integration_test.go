//go:build integration

package repository

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// Only the first completed poll fails, inside the real billing transaction
// after the balance update. It must leave neither a debit nor a dedup key.
type grokVideoFailFirstBilling struct {
	service.UsageBillingRepository
	calls    atomic.Int32
	firstErr error // written on the first synchronous poll, before the concurrent wave
}

func (r *grokVideoFailFirstBilling) Apply(ctx context.Context, cmd *service.UsageBillingCommand) (*service.UsageBillingApplyResult, error) {
	if r.calls.Add(1) == 1 {
		// A missing API key row makes the API key quota step fail. That step runs
		// after the balance debit and before the account quota step, which now
		// skips a missing account instead of failing.
		attempt := *cmd
		attempt.APIKeyQuotaCost = 1
		attempt.APIKeyID = -1
		result, err := r.UsageBillingRepository.Apply(ctx, &attempt)
		r.firstErr = err
		return result, err
	}
	return r.UsageBillingRepository.Apply(ctx, cmd)
}

// Holds the first `hold` concurrent wave settlements at the billing repository
// entry, before any of them enters the real SQL transaction. Only calls made
// while armed are held, so the forced rollback and the legacy checks are not
// affected. The hold is released when `hold` attempts have arrived, or after a
// bounded wait that is recorded as a timeout.
type grokVideoBarrierBilling struct {
	service.UsageBillingRepository
	armed    atomic.Bool
	hold     int32
	entries  atomic.Int32
	arrived  chan struct{}
	timedOut atomic.Bool
}

const grokVideoBarrierTimeout = 5 * time.Second

func (r *grokVideoBarrierBilling) Apply(ctx context.Context, cmd *service.UsageBillingCommand) (*service.UsageBillingApplyResult, error) {
	if r.armed.Load() {
		if r.entries.Add(1) == r.hold {
			close(r.arrived)
		}
		select {
		case <-r.arrived:
		case <-time.After(grokVideoBarrierTimeout):
			r.timedOut.Store(true)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return r.UsageBillingRepository.Apply(ctx, cmd)
}

type grokVideoFakeUpstream struct {
	service.HTTPUpstream
	ownerID    int64
	ownerToken string
	taskID     string
	statusBody atomic.Value // string; controlled by test between requests
	calls      atomic.Int32
}

func (f *grokVideoFakeUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	call := f.calls.Add(1)
	if accountID != f.ownerID {
		return nil, fmt.Errorf("video request routed to account %d instead of %d", accountID, f.ownerID)
	}
	var body, contentType string
	switch {
	case req.Method == http.MethodPost && req.URL.Path == "/v1/videos/generations" && req.Header.Get("Authorization") == "Bearer "+f.ownerToken:
		body, contentType = fmt.Sprintf(`{"request_id":%q}`, f.taskID), "application/json"
	case req.Method == http.MethodGet && req.URL.Host == "vidgen.x.ai" && req.URL.Path == "/fixture.mp4" && req.Header.Get("Authorization") == "":
		body, contentType = "fixture video", "video/mp4"
	case req.Method == http.MethodGet && strings.Contains(req.URL.Path, "/videos/") && req.Header.Get("Authorization") == "Bearer "+f.ownerToken:
		body, contentType = f.statusBody.Load().(string), "application/json"
	default:
		return nil, fmt.Errorf("unexpected fake upstream request: %s %s", req.Method, req.URL.Path)
	}
	return &http.Response{
		StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)),
		Header: http.Header{"Content-Type": {contentType}, "X-Request-Id": {fmt.Sprintf("fixture-%d", call)}},
	}, nil
}

func TestGrokVideoBindingSurvivesCacheLossAndSettlesOnce(t *testing.T) {
	ctx := context.Background()
	client := testEntClient(t)
	id := uuid.NewString()
	price := 0.25
	group := mustCreateGroup(t, client, &service.Group{
		Name: "video-" + id, Platform: service.PlatformGrok, RateMultiplier: 1, AllowImageGeneration: true, VideoPrice480P: &price,
	})
	user := mustCreateUser(t, client, &service.User{Email: id + "@example.com", Balance: 10, Concurrency: 32})
	key := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, GroupID: &group.ID, Key: "fixture-" + id})
	key.User, key.Group = user, group
	accountRepo := NewAccountRepository(client, integrationDB, nil)
	const token = "fixture-owner-token"
	owner := mustCreateAccount(t, client, &service.Account{
		Name: "owner-" + id, Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
		Concurrency: 32, Credentials: map[string]any{"api_key": token},
	})
	require.NoError(t, accountRepo.BindGroups(ctx, owner.ID, []int64{group.ID}))

	upstream := &grokVideoFakeUpstream{ownerID: owner.ID, ownerToken: token, taskID: id}
	upstream.statusBody.Store(`{"status":"pending"}`)
	cfg := &config.Config{}
	cfg.Default.RateMultiplier = 1
	userRepo := NewUserRepository(client, integrationDB)
	billingCache := service.NewBillingCacheService(NewBillingCache(integrationRedis), userRepo, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCache.Stop)
	concurrency := service.NewConcurrencyService(NewConcurrencyCache(integrationRedis, 1, 30))
	cache := NewGatewayCache(integrationRedis, integrationDB)
	logs := NewUsageLogRepository(client, integrationDB)
	billing := &grokVideoFailFirstBilling{UsageBillingRepository: NewUsageBillingRepository(client, integrationDB)}
	gate := &grokVideoBarrierBilling{UsageBillingRepository: billing, hold: 2, arrived: make(chan struct{})}
	gateway := service.NewOpenAIGatewayService(accountRepo, logs, gate, userRepo, nil, nil, cache, cfg,
		nil, concurrency, service.NewBillingService(cfg, nil), nil, billingCache, upstream, &service.DeferredService{},
		nil, nil, nil, nil, nil, nil, nil)
	h := handler.NewOpenAIGatewayHandler(gateway, concurrency, billingCache, &service.APIKeyService{}, nil, nil, nil, cfg)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		authKey := c.Request.Context().Value(grokFixtureAuthKey{}).(*service.APIKey)
		c.Set(string(middleware.ContextKeyAPIKey), authKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: authKey.User.ID, Concurrency: 32})
	})
	router.POST("/v1/videos/generations", h.GrokVideoGeneration)
	router.GET("/v1/videos/generations/:request_id", h.GrokVideoStatus)
	router.GET("/v1/videos/edits/:request_id/content", h.GrokVideoContent)
	request := func(method, path, body string, authKey *service.APIKey) *httptest.ResponseRecorder {
		requestCtx := context.WithValue(ctx, grokFixtureAuthKey{}, authKey)
		requestCtx = context.WithValue(requestCtx, ctxkey.ClientRequestID, uuid.NewString())
		req := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(requestCtx)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	assertNoDebit := func() {
		t.Helper()
		u, err := userRepo.GetByID(ctx, user.ID)
		require.NoError(t, err)
		require.InDelta(t, 10, u.Balance, 1e-9)
		var dedup, usage int
		require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT count(*) FROM usage_billing_dedup WHERE api_key_id=$1", key.ID).Scan(&dedup))
		require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT count(*) FROM usage_logs WHERE api_key_id=$1", key.ID).Scan(&usage))
		require.Zero(t, dedup)
		require.Zero(t, usage)
	}

	created := request(http.MethodPost, "/v1/videos/generations", `{"model":"grok-imagine-video-1.5","duration":1,"resolution":"480p","prompt":"fixture"}`, key)
	require.Equal(t, http.StatusOK, created.Code, created.Body.String())
	require.JSONEq(t, fmt.Sprintf(`{"request_id":%q}`, id), created.Body.String())
	assertNoDebit()
	bindings := logs.(*usageLogRepository)
	stored, err := bindings.GetGrokVideoTaskBinding(ctx, key.ID, user.ID, key.GroupID, id)
	require.NoError(t, err)
	require.Equal(t, owner.ID, stored.AccountID)
	require.NotNil(t, stored.Billing)
	require.Equal(t, 1, stored.Billing.Duration)
	require.Equal(t, "480p", stored.Billing.Resolution)

	cacheKey := "openai:" + service.GrokMediaVideoRequestSessionHash(id, user.ID, key.ID)
	cached, err := cache.GetSessionAccountID(ctx, group.ID, cacheKey)
	require.NoError(t, err)
	require.Equal(t, owner.ID, cached)
	require.NoError(t, cache.DeleteSessionAccountID(ctx, group.ID, cacheKey))
	statusPath := "/v1/videos/generations/" + id
	contentPath := "/v1/videos/edits/" + id + "/content"
	pending := request(http.MethodGet, statusPath, "", key)
	require.Equal(t, http.StatusOK, pending.Code, pending.Body.String())
	require.JSONEq(t, `{"status":"pending"}`, pending.Body.String())
	cached, err = cache.GetSessionAccountID(ctx, group.ID, cacheKey)
	require.NoError(t, err)
	require.Equal(t, owner.ID, cached)
	upstream.statusBody.Store(`{"status":"failed"}`)
	failed := request(http.MethodGet, statusPath, "", key)
	require.Equal(t, http.StatusOK, failed.Code, failed.Body.String())
	require.JSONEq(t, `{"status":"failed"}`, failed.Body.String())
	assertNoDebit()
	require.Zero(t, billing.calls.Load())

	for _, scope := range []struct {
		name string
		edit func(*service.APIKey)
	}{
		{"other key", func(k *service.APIKey) { k.ID++ }},
		{"other user", func(k *service.APIKey) { u := *k.User; u.ID++; k.User = &u }},
		{"other group", func(k *service.APIKey) { g := group.ID + 1; k.GroupID = &g }},
		{"nil group", func(k *service.APIKey) { k.GroupID, k.Group = nil, nil }},
	} {
		t.Run(scope.name, func(t *testing.T) {
			other := *key
			scope.edit(&other)
			calls := upstream.calls.Load()
			for _, path := range []string{statusPath, contentPath} {
				denied := request(http.MethodGet, path, "", &other)
				require.Equal(t, http.StatusNotFound, denied.Code, denied.Body.String())
			}
			require.Equal(t, calls, upstream.calls.Load())
		})
	}

	// Even a stale same-scope Redis value can't reroute the task.
	require.NoError(t, cache.SetSessionAccountID(ctx, group.ID, cacheKey, owner.ID+1, time.Minute))
	// An approved locator alone is not proof of billable completion. Only
	// the official xAI terminal status (done) plus a locator can settle.
	upstream.statusBody.Store(`{"status":"completed","video":{"url":"https://vidgen.x.ai/fixture.mp4?sig=fixture"}}`)
	nonterminal := request(http.MethodGet, statusPath, "", key)
	require.Equal(t, http.StatusOK, nonterminal.Code, nonterminal.Body.String())
	require.JSONEq(t, fmt.Sprintf(`{"status":"completed","video":{"url":%q}}`, "/v1/videos/"+id+"/content"), nonterminal.Body.String())
	assertNoDebit()
	require.Zero(t, billing.calls.Load())

	upstream.statusBody.Store(`{"status":"done"}`)
	withoutLocator := request(http.MethodGet, statusPath, "", key)
	require.Equal(t, http.StatusOK, withoutLocator.Code, withoutLocator.Body.String())
	require.JSONEq(t, `{"status":"done"}`, withoutLocator.Body.String())
	assertNoDebit()
	require.Zero(t, billing.calls.Load())

	upstream.statusBody.Store(`{"status":"done","video":{"url":"https://vidgen.x.ai/fixture.mp4?sig=fixture"}}`)
	complete := request(http.MethodGet, statusPath, "", key)
	require.Equal(t, http.StatusOK, complete.Code, complete.Body.String())
	require.JSONEq(t, fmt.Sprintf(`{"status":"done","video":{"url":%q}}`, "/v1/videos/"+id+"/content"), complete.Body.String())
	require.EqualValues(t, 1, billing.calls.Load())
	require.ErrorIs(t, billing.firstErr, service.ErrAPIKeyNotFound)
	assertNoDebit()
	first, err := bindings.GetGrokVideoTaskBinding(ctx, key.ID, user.ID, key.GroupID, id)
	require.NoError(t, err)
	require.False(t, first.FirstCompletedAt.IsZero())
	later, err := bindings.ObserveGrokVideoTaskCompletion(ctx, key.ID, user.ID, key.GroupID, id, owner.ID, first.FirstCompletedAt.Add(time.Hour))
	require.NoError(t, err)
	require.True(t, later.Equal(first.FirstCompletedAt))
	require.NoError(t, cache.DeleteSessionAccountID(ctx, group.ID, cacheKey))

	// A later wave races fresh status and content requests with unique poll IDs.
	const polls = 6
	responses := make([]*httptest.ResponseRecorder, polls)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range responses {
		path := statusPath
		if i%2 == 1 {
			path = contentPath
		}
		wg.Go(func() { <-start; responses[i] = request(http.MethodGet, path, "", key) })
	}
	gate.armed.Store(true)
	close(start)
	wg.Wait()
	gate.armed.Store(false)
	require.False(t, gate.timedOut.Load(), "held wave settlements were not released by simultaneous arrival")
	require.GreaterOrEqual(t, gate.entries.Load(), int32(2), "fewer than two wave settlements reached the billing entry")
	for i, response := range responses {
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		if i%2 == 1 {
			require.Equal(t, "fixture video", response.Body.String())
		}
	}
	cached, err = cache.GetSessionAccountID(ctx, group.ID, cacheKey)
	require.NoError(t, err)
	require.Equal(t, owner.ID, cached)
	u, err := userRepo.GetByID(ctx, user.ID)
	require.NoError(t, err)
	require.InDelta(t, 10-price, u.Balance, 1e-9)
	var dedup, count int
	var durationMS int64
	var actual float64
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT count(*) FROM usage_billing_dedup WHERE api_key_id=$1", key.ID).Scan(&dedup))
	require.Equal(t, 1, dedup)
	require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT count(*), sum(actual_cost), max(duration_ms) FROM usage_logs WHERE api_key_id=$1 AND video_task_id=$2", key.ID, id).Scan(&count, &actual, &durationMS))
	require.Equal(t, first.FirstCompletedAt.Sub(first.CreatedAt).Milliseconds(), durationMS)
	require.Equal(t, 1, count)
	require.InDelta(t, price, actual, 1e-9)

	legacyID := "legacy-" + id
	require.NoError(t, bindings.CreateGrokVideoTaskBinding(ctx, key.ID, user.ID, key.GroupID, legacyID, owner.ID))
	require.NoError(t, bindings.CreateGrokVideoTaskWithBilling(ctx, key.ID, user.ID, key.GroupID, legacyID, owner.ID, *stored.Billing))
	legacy, err := bindings.GetGrokVideoTaskBinding(ctx, key.ID, user.ID, key.GroupID, legacyID)
	require.NoError(t, err)
	require.Nil(t, legacy.Billing)
	_, err = bindings.ObserveGrokVideoTaskCompletion(ctx, key.ID, user.ID, key.GroupID, legacyID, owner.ID, time.Now())
	require.ErrorIs(t, err, service.ErrUsageLogNotFound)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = bindings.ObserveGrokVideoTaskCompletion(cancelled, key.ID, user.ID, key.GroupID, id, owner.ID, time.Now())
	require.ErrorIs(t, err, context.Canceled)
	before := billing.calls.Load()
	legacyStatus := request(http.MethodGet, "/v1/videos/generations/"+legacyID, "", key)
	require.Equal(t, http.StatusOK, legacyStatus.Code, legacyStatus.Body.String())
	require.Equal(t, before, billing.calls.Load())
}

type grokFixtureAuthKey struct{}

func TestGrokVideoBindingConflict(t *testing.T) {
	ctx := context.Background()
	repo := NewUsageLogRepository(testEntClient(t), integrationDB).(*usageLogRepository)
	group, otherGroup := int64(101), int64(102)
	id := uuid.NewString()
	snapshot := service.GrokVideoBillingSnapshot{Model: "grok-imagine-video", BillingModel: "grok-imagine-video", Resolution: "480p", Duration: 2}
	require.NoError(t, repo.CreateGrokVideoTaskWithBilling(ctx, 111, 222, &group, id, 333, snapshot))
	require.NoError(t, repo.CreateGrokVideoTaskWithBilling(ctx, 111, 222, &group, id, 333, snapshot))
	require.ErrorIs(t, repo.CreateGrokVideoTaskWithBilling(ctx, 111, 222, &group, id, 334, snapshot), service.ErrGrokVideoTaskBindingConflict)
	require.ErrorIs(t, repo.CreateGrokVideoTaskWithBilling(ctx, 111, 222, &otherGroup, id, 333, snapshot), service.ErrGrokVideoTaskBindingConflict)
	mutated := snapshot
	mutated.Duration++
	require.ErrorIs(t, repo.CreateGrokVideoTaskWithBilling(ctx, 111, 222, &group, id, 333, mutated), service.ErrGrokVideoTaskBindingConflict)
	bound, err := repo.GetGrokVideoTaskBinding(ctx, 111, 222, &group, id)
	require.NoError(t, err)
	require.EqualValues(t, 333, bound.AccountID)
	require.Equal(t, &snapshot, bound.Billing)
}

// Two real PostgreSQL transactions race to write the NULL first_completed_at of
// one binding. Session A holds the row lock; session B must block on it in
// PostgreSQL (verified through pg_blocking_pids) until A commits. Both must then
// return A's timestamp, and the stored value must be A's timestamp.
func TestGrokVideoFirstCompletionRacesOnRowLockAcrossSQLTx(t *testing.T) {
	const sessionTimeout = 30 * time.Second
	const blockedWait = 10 * time.Second
	ctx := context.Background()
	client := testEntClient(t)
	bindings := NewUsageLogRepository(client, integrationDB).(*usageLogRepository)
	id := uuid.NewString()
	apiKeyID, userID, accountID := int64(111), int64(222), int64(333)
	group := int64(101)
	snapshot := service.GrokVideoBillingSnapshot{Model: "grok-imagine-video", BillingModel: "grok-imagine-video", Resolution: "480p", Duration: 1}
	require.NoError(t, bindings.CreateGrokVideoTaskWithBilling(ctx, apiKeyID, userID, &group, id, accountID, snapshot))

	var initialNull bool
	require.NoError(t, integrationDB.QueryRowContext(ctx,
		"SELECT first_completed_at IS NULL FROM grok_video_task_bindings WHERE api_key_id=$1 AND user_id=$2 AND task_id=$3",
		apiKeyID, userID, id).Scan(&initialNull))
	require.True(t, initialNull, "fixture must start with NULL first_completed_at")

	ctxA, cancelA := context.WithTimeout(ctx, sessionTimeout)
	ctxB, cancelB := context.WithTimeout(ctx, sessionTimeout)
	t.Cleanup(func() { cancelB(); cancelA() })

	txA, err := integrationDB.BeginTx(ctxA, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = txA.Rollback() })
	var pidA int32
	require.NoError(t, txA.QueryRowContext(ctxA, "SELECT pg_backend_pid()").Scan(&pidA))
	t1 := time.Now().UTC().Truncate(time.Microsecond)
	firstA, err := newUsageLogRepositoryWithSQL(client, txA).ObserveGrokVideoTaskCompletion(ctxA, apiKeyID, userID, &group, id, accountID, t1)
	require.NoError(t, err)
	require.True(t, firstA.Equal(t1), "session A must write its own timestamp, got %s", firstA)

	txB, err := integrationDB.BeginTx(ctxB, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = txB.Rollback() })
	var pidB int32
	require.NoError(t, txB.QueryRowContext(ctxB, "SELECT pg_backend_pid()").Scan(&pidB))
	t2 := t1.Add(time.Second)
	type settlement struct {
		first time.Time
		err   error
	}
	settled := make(chan settlement, 1)
	go func() {
		first, err := newUsageLogRepositoryWithSQL(client, txB).ObserveGrokVideoTaskCompletion(ctxB, apiKeyID, userID, &group, id, accountID, t2)
		settled <- settlement{first, err}
	}()

	// Observe session B waiting on session A in PostgreSQL. Use the pool so the
	// observation does not depend on either session's transaction.
	deadline := time.Now().Add(blockedWait)
	var waitType, waitEvent string
	var blockedByA bool
	for {
		require.NoError(t, integrationDB.QueryRowContext(ctx, `
			SELECT COALESCE(wait_event_type, ''), COALESCE(wait_event, ''), $2::int4 = ANY(pg_blocking_pids(pid))
			FROM pg_stat_activity WHERE pid = $1`, pidB, pidA).Scan(&waitType, &waitEvent, &blockedByA))
		if blockedByA {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("session B (pid %d) did not block on session A (pid %d) within %s; last wait=%s/%s",
				pidB, pidA, blockedWait, waitType, waitEvent)
		}
		time.Sleep(10 * time.Millisecond)
	}
	require.Equal(t, "Lock", waitType, "session B must wait on a PostgreSQL lock")
	select {
	case r := <-settled:
		t.Fatalf("session B returned before session A committed: first=%s err=%v", r.first, r.err)
	default:
	}
	t.Logf("lock evidence: session B pid=%d wait=%s/%s blocked_by_pid=%d", pidB, waitType, waitEvent, pidA)

	require.NoError(t, txA.Commit())
	var r settlement
	select {
	case r = <-settled:
	case <-time.After(blockedWait):
		t.Fatalf("session B did not finish within %s after session A committed", blockedWait)
	}
	require.NoError(t, r.err)
	require.True(t, r.first.Equal(t1), "session B must return session A's first_completed_at, got %s want %s", r.first, t1)
	require.NoError(t, txB.Commit())

	var final time.Time
	require.NoError(t, integrationDB.QueryRowContext(ctx,
		"SELECT first_completed_at FROM grok_video_task_bindings WHERE api_key_id=$1 AND user_id=$2 AND task_id=$3",
		apiKeyID, userID, id).Scan(&final))
	require.True(t, final.Equal(t1), "stored first_completed_at must be session A's value %s, got %s", t1, final)
	require.False(t, final.Equal(t2), "session B's later timestamp must not overwrite the first one")
	t.Logf("settled: A wrote %s, B returned %s, stored %s", t1.Format(time.RFC3339Nano), r.first.Format(time.RFC3339Nano), final.Format(time.RFC3339Nano))
}
