//go:build integration

package repository

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	redisclient "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// ac70RunRedis builds real Redis clients that share one throwaway key prefix, so
// the test may close a client (simulating a crashed process) and open another
// against the same durable keys without touching other tests' data.
type ac70RunRedis struct {
	t      *testing.T
	prefix string
	opened []*redisclient.Client
}

func ac70NewRunRedis(t *testing.T) *ac70RunRedis {
	t.Helper()
	r := &ac70RunRedis{
		t:      t,
		prefix: fmt.Sprintf("it:%s:%d:ac70:", strings.ReplaceAll(t.Name(), "/", "_"), time.Now().UnixNano()),
	}
	t.Cleanup(func() {
		ctx := context.Background()
		var cursor uint64
		for {
			keys, next, err := integrationRedis.Scan(ctx, cursor, r.prefix+"*", 500).Result()
			require.NoError(t, err)
			if len(keys) > 0 {
				require.NoError(t, integrationRedis.Unlink(ctx, keys...).Err())
			}
			if next == 0 {
				break
			}
			cursor = next
		}
		for _, c := range r.opened {
			_ = c.Close()
		}
	})
	return r
}

func (r *ac70RunRedis) client() *redisclient.Client {
	opts := *integrationRedis.Options()
	c := redisclient.NewClient(&opts)
	c.AddHook(prefixHook{prefix: r.prefix})
	r.opened = append(r.opened, c)
	return c
}

type ac70SlogEntry struct {
	Level    string `json:"level"`
	Message  string `json:"msg"`
	UserID   int64  `json:"user_id"`
	Platform string `json:"platform"`
	Error    string `json:"err"`
}

func ac70CaptureDefaultSlog(t *testing.T) (*bytes.Buffer, func()) {
	t.Helper()
	previous := slog.Default()
	buf := &bytes.Buffer{}
	slog.SetDefault(slog.New(slog.NewJSONHandler(buf, nil)))
	return buf, func() { slog.SetDefault(previous) }
}

func ac70ParseSlog(t *testing.T, buf *bytes.Buffer) []ac70SlogEntry {
	t.Helper()
	var entries []ac70SlogEntry
	decoder := json.NewDecoder(bytes.NewReader(buf.Bytes()))
	for decoder.More() {
		var entry ac70SlogEntry
		require.NoError(t, decoder.Decode(&entry))
		entries = append(entries, entry)
	}
	return entries
}

type ac70LogSink struct {
	mu       sync.Mutex
	messages []string
}

func (s *ac70LogSink) WriteLogEvent(event *logger.LogEvent) {
	if event == nil {
		return
	}
	s.mu.Lock()
	s.messages = append(s.messages, event.Message)
	s.mu.Unlock()
}

func (s *ac70LogSink) contains(substring string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, message := range s.messages {
		if strings.Contains(message, substring) {
			return true
		}
	}
	return false
}

// TestV06AC70AdminInvalidationFailureLeavesMutationAndAlerts drives the real
// admin handlers, real repository and real Redis. The Redis client is closed at
// the invalidation boundary, which is a storage-layer failure rather than a
// fixture error string. The documented trade-off is asserted explicitly: the
// database mutation commits, the handler still returns 200, every invalidation
// attempt emits an ALERT, and the stale projection remains until a retry.
func TestV06AC70AdminInvalidationFailureLeavesMutationAndAlerts(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	client, db := isolatedSuiteDB(t)
	runRedis := ac70NewRunRedis(t)
	quotaRepo := NewUserPlatformQuotaRepository(client)
	quotas := NewUserPlatformQuotaServiceAdapter(quotaRepo)
	users := NewUserRepository(client, db)
	user := mustCreateUser(t, client, &service.User{Balance: 100})
	const platform = service.PlatformAnthropic

	cfg := &config.Config{}
	cfg.Billing.UserPlatformQuotaCacheTTLSeconds = 3600
	cfg.Billing.UserPlatformQuotaSentinelTTLSeconds = 60

	newBilling := func(cache service.BillingCache) *service.BillingCacheService {
		t.Helper()
		billing := service.NewBillingCacheService(cache, users, nil, nil, nil, nil, cfg, quotas)
		t.Cleanup(billing.Stop)
		return billing
	}
	newRouter := func(cache service.BillingCache) *gin.Engine {
		t.Helper()
		gin.SetMode(gin.TestMode)
		billing := newBilling(cache)
		adminSvc := service.NewAdminService(users, nil, nil, nil, nil, nil, nil, nil, billing, nil, nil, nil, client, nil, nil, nil, nil, nil)
		handler := admin.NewUserHandler(adminSvc, nil, quotas, cache, nil, nil, nil)
		router := gin.New()
		router.PUT("/admin/users/:id/platform-quotas", handler.UpdateUserPlatformQuotas)
		router.POST("/admin/users/:id/platform-quotas/reset", handler.ResetUserPlatformQuotaWindow)
		return router
	}
	mutate := func(router *gin.Engine, method, suffix, body string) *httptest.ResponseRecorder {
		t.Helper()
		path := fmt.Sprintf("/admin/users/%d/platform-quotas%s", user.ID, suffix)
		req := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, req)
		return recorder
	}
	readRow := func() *UserPlatformQuotaRecord {
		t.Helper()
		row, err := quotaRepo.GetByUserPlatform(ctx, user.ID, platform)
		require.NoError(t, err)
		require.NotNil(t, row)
		return row
	}
	projection := func(cache service.BillingCache, wantHit bool) *service.UserPlatformQuotaCacheEntry {
		t.Helper()
		entry, hit, err := cache.GetUserPlatformQuotaCache(ctx, user.ID, platform)
		require.NoError(t, err)
		require.Equal(t, wantHit, hit)
		if wantHit {
			require.NotNil(t, entry)
		}
		return entry
	}

	// Seed a limit and usage, then warm the projection through the real
	// eligibility service so the admin mutation has something stale to invalidate.
	limitOne := 1.0
	require.NoError(t, quotas.UpsertForUser(ctx, user.ID, []service.UserPlatformQuotaRecord{
		{UserID: user.ID, Platform: platform, DailyLimitUSD: &limitOne},
	}))
	require.NoError(t, quotaRepo.IncrementUsageWithReset(ctx, user.ID, platform, 5, time.Now()))

	slogBuffer, restoreSlog := ac70CaptureDefaultSlog(t)
	defer restoreSlog()

	rdb1 := runRedis.client()
	cache1 := &billingCache{rdb: rdb1}
	billing1 := newBilling(cache1)
	// Exhausted, but the failed check still loads the SQL projection into Redis.
	require.ErrorIs(t, billing1.CheckBillingEligibility(ctx, user, nil, nil, nil, platform), service.ErrUserPlatformDailyQuotaExhausted)
	warm := projection(cache1, true)
	require.NotNil(t, warm.DailyLimitUSD)
	require.Equal(t, 1.0, *warm.DailyLimitUSD)
	require.Equal(t, 5.0, warm.DailyUsageUSD)
	require.NoError(t, rdb1.Close(), "simulate Redis unavailable at the invalidation boundary")

	router1 := newRouter(cache1)
	require.Equal(t, http.StatusOK, mutate(router1, http.MethodPut, "", `{"quotas":[{"platform":"anthropic","daily_limit_usd":10}]}`).Code,
		"a failed invalidation must not fail or roll back the admin mutation")
	updated := readRow()
	require.NotNil(t, updated.DailyLimitUSD)
	require.Equal(t, 10.0, *updated.DailyLimitUSD, "database mutation persists")
	require.Equal(t, 5.0, updated.DailyUsageUSD, "limit change preserves recorded usage")

	alerts := ac70ParseSlog(t, slogBuffer)
	var upsertAlerted []string
	for _, entry := range alerts {
		if !strings.HasPrefix(entry.Message, "ALERT: quota cache invalidation failed after UpsertForUser") {
			continue
		}
		require.Equal(t, "ERROR", entry.Level)
		require.EqualValues(t, user.ID, entry.UserID)
		require.Contains(t, entry.Error, "client is closed")
		upsertAlerted = append(upsertAlerted, entry.Platform)
	}
	require.ElementsMatch(t, service.AllowedQuotaPlatforms, upsertAlerted, "every invalidated platform alerts")

	// A fresh process sees the stale projection and proves it was not deleted.
	rdb2 := runRedis.client()
	cache2 := &billingCache{rdb: rdb2}
	stale := projection(cache2, true)
	require.NotNil(t, stale.DailyLimitUSD)
	require.Equal(t, 1.0, *stale.DailyLimitUSD, "failed invalidation leaves the old limit active until expiry")
	require.Equal(t, 5.0, stale.DailyUsageUSD)

	// Retrying the same admin operation through a working cache invalidates.
	router2 := newRouter(cache2)
	require.Equal(t, http.StatusOK, mutate(router2, http.MethodPut, "", `{"quotas":[{"platform":"anthropic","daily_limit_usd":9}]}`).Code)
	projection(cache2, false)
	require.Equal(t, 9.0, *readRow().DailyLimitUSD)

	billing2 := newBilling(cache2)
	require.NoError(t, billing2.CheckBillingEligibility(ctx, user, nil, nil, nil, platform))
	warmReset := projection(cache2, true)
	require.Equal(t, 5.0, warmReset.DailyUsageUSD)
	require.NoError(t, rdb2.Close())

	// Reset path: the handler resets SQL first, then fails to invalidate.
	router2 = newRouter(cache2)
	require.Equal(t, http.StatusOK, mutate(router2, http.MethodPost, "/reset", `{"platform":"anthropic","window":"daily"}`).Code)
	reset := readRow()
	require.Zero(t, reset.DailyUsageUSD, "reset persists in SQL")
	require.Equal(t, 5.0, reset.WeeklyUsageUSD)
	require.Equal(t, 5.0, reset.MonthlyUsageUSD)

	alerts = ac70ParseSlog(t, slogBuffer)
	var resetAlerted []string
	for _, entry := range alerts {
		if !strings.HasPrefix(entry.Message, "ALERT: quota cache invalidation failed after ResetExpiredWindow") {
			continue
		}
		require.Equal(t, "ERROR", entry.Level)
		require.EqualValues(t, user.ID, entry.UserID)
		require.Contains(t, entry.Error, "client is closed")
		resetAlerted = append(resetAlerted, entry.Platform)
	}
	require.Equal(t, []string{platform}, resetAlerted)

	rdb3 := runRedis.client()
	cache3 := &billingCache{rdb: rdb3}
	staleReset := projection(cache3, true)
	require.Equal(t, 5.0, staleReset.DailyUsageUSD, "reset without invalidation keeps the old usage visible")
	require.Equal(t, 9.0, *staleReset.DailyLimitUSD)

	// A retried reset invalidates and the next eligibility load repairs the projection.
	router3 := newRouter(cache3)
	require.Equal(t, http.StatusOK, mutate(router3, http.MethodPost, "/reset", `{"platform":"anthropic","window":"daily"}`).Code)
	projection(cache3, false)
	billing3 := newBilling(cache3)
	require.NoError(t, billing3.CheckBillingEligibility(ctx, user, nil, nil, nil, platform))
	repaired := projection(cache3, true)
	require.Zero(t, repaired.DailyUsageUSD, "repaired projection reflects the committed reset")
	require.Equal(t, 9.0, *repaired.DailyLimitUSD)
}

// ac70CrashAckCache delegates the read to the real journal and closes the real
// Redis client immediately before ACK, which is the crash window between a
// committed SQL batch and its acknowledgement.
type ac70CrashAckCache struct {
	*billingCache
	rdb *redisclient.Client
}

func (c *ac70CrashAckCache) AckQuotaUsage(ctx context.Context, events []service.QuotaUsageEvent) error {
	_ = c.rdb.Close()
	return c.billingCache.AckQuotaUsage(ctx, events)
}

// TestV06AC70FlusherACKFailureAlertsAndCrashRecoveryReplaysOnce drives the
// production flusher, real journal and real SQL. ACK fails at the storage layer
// (the Redis client is closed), the retained batch alerts, and a fresh process
// with a new client replays the already committed prefix without double
// counting before clearing the journal.
func TestV06AC70FlusherACKFailureAlertsAndCrashRecoveryReplaysOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	client := isolatedSuiteClient(t)
	runRedis := ac70NewRunRedis(t)
	repo := &userPlatformQuotaRepository{client: client}
	quotas := NewUserPlatformQuotaServiceAdapter(repo)
	user := mustCreateUserForQuota(t, client)
	const platform = service.PlatformOpenAI

	limit := 1000.0
	require.NoError(t, repo.UpsertForUser(ctx, user, []UserPlatformQuotaRecord{
		{Platform: platform, DailyLimitUSD: &limit},
	}))
	row, err := repo.GetByUserPlatform(ctx, user, platform)
	require.NoError(t, err)

	rdb1 := runRedis.client()
	seed := func(cache *billingCache) {
		t.Helper()
		require.NoError(t, cache.SetUserPlatformQuotaCache(ctx, user, platform, &service.UserPlatformQuotaCacheEntry{
			QuotaRowID: row.RowID, DailyLimitUSD: &limit, SchemaVersion: service.UserPlatformQuotaCacheSchemaV1, SeedOnly: true,
		}, time.Hour))
	}
	seed(&billingCache{rdb: rdb1})
	crashCache := &ac70CrashAckCache{billingCache: &billingCache{rdb: rdb1}, rdb: rdb1}

	require.NoError(t, logger.Init(logger.InitOptions{
		Level:       "debug",
		Format:      "json",
		ServiceName: "sub2api",
		Environment: "test",
		Output:      logger.OutputOptions{ToStdout: true},
		Sampling:    logger.SamplingOptions{Enabled: false},
	}))
	sink := &ac70LogSink{}
	logger.SetSink(sink)
	t.Cleanup(func() { logger.SetSink(nil) })

	at := time.Now().UTC().Truncate(time.Microsecond)
	for i, cost := range []float64{0.25, 0.75} {
		captured, err := crashCache.CaptureQuotaUsageForRow(ctx, user, platform, cost, at.Add(time.Duration(i)*time.Microsecond), time.Hour, row.RowID)
		require.NoError(t, err)
		require.True(t, captured)
	}
	cfg := &config.Config{}
	cfg.Billing.UserPlatformQuotaFlusherEnabled = true
	cfg.Billing.UserPlatformQuotaFlushIntervalMs = int(time.Hour / time.Millisecond)
	cfg.Billing.UserPlatformQuotaFlushBatchSize = 1

	crashed := service.NewUserPlatformQuotaUsageFlusher(cfg, crashCache, quotas)
	crashed.Start()
	crashed.Stop()
	require.NotZero(t, crashed.Stats()["flush_error"], "ACK failure must be counted")
	require.True(t, sink.contains("ALERT: quota batch retained for retry"), "ACK failure must alert")
	require.True(t, sink.contains("client is closed"), "alert must carry the storage error")

	committed := func() float64 {
		t.Helper()
		row, err := repo.GetByUserPlatform(ctx, user, platform)
		require.NoError(t, err)
		return row.DailyUsageUSD
	}
	require.Equal(t, 0.25, committed(), "only the batch committed before the crashed ACK is applied")

	// A new process with a new client over the same journal recovers exactly once.
	rdb2 := runRedis.client()
	cache2 := &billingCache{rdb: rdb2}
	recovered := service.NewUserPlatformQuotaUsageFlusher(cfg, cache2, quotas)
	recovered.Start()
	recovered.Stop()
	require.Zero(t, recovered.Stats()["flush_error"])
	require.EqualValues(t, 2, recovered.Stats()["flush_success"], "the committed prefix is replayed once, then the tail")
	require.EqualValues(t, 2, recovered.Stats()["flush_batch_size"])
	require.Equal(t, 1.0, committed(), "recovery must not double-apply the committed batch")

	remaining, err := cache2.ReadQuotaUsage(ctx, 10)
	require.NoError(t, err)
	require.Empty(t, remaining)
	pending, err := rdb2.HLen(ctx, quotaJournalPendingKey).Result()
	require.NoError(t, err)
	require.Zero(t, pending)
}
