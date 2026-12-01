//go:build unit

package service

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

// This file holds the remaining local V06-T29 / AC70 clauses that were not
// already asserted by the existing quota flusher tests:
//   - default-off means no timer at all (proven under virtual time);
//   - enabled with a journal/writer that cannot be adapted alerts once and
//     keeps the old direct persistence path;
//   - the HasLimit guard suppresses journal/direct writes for platforms with
//     no configured limits, including the projection-miss reload path;
//   - an exhausted drain budget is visible in the log, not only in Stats;
//   - Stop without Start never drains.

func TestT29AC70DisabledFlusherHasNoTimer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := &config.Config{}
		cfg.Billing.UserPlatformQuotaFlushIntervalMs = 1
		cfg.Billing.UserPlatformQuotaFlushBatchSize = 6000
		journal := &quotaJournalFake{events: []QuotaUsageEvent{{ID: "1-0", MS: 1, RowID: 7}}}
		writer := &quotaBatchFake{}

		flusher := NewUserPlatformQuotaUsageFlusher(cfg, journal, writer)
		flusher.Start()
		time.Sleep(10 * time.Second)
		synctest.Wait()

		require.Nil(t, flusher.cancel, "disabled flusher must not create a cancellation context")
		require.Zero(t, journal.read, "disabled flusher must not read the journal")
		require.Zero(t, writer.calls, "disabled flusher must not write quota usage")
		require.Equal(t, int64(0), flusher.Stats()["flush_success"])

		flusher.Stop()
		flusher.Stop()
		require.Zero(t, journal.read)
		require.Zero(t, writer.calls)
	})
}

func TestT29AC70EnabledWithoutJournalOrWriterAlertsAndFallsBack(t *testing.T) {
	sink, restore := captureStructuredLog(t)
	t.Cleanup(restore)

	cfg := &config.Config{}
	cfg.Billing.UserPlatformQuotaFlusherEnabled = true
	cfg.Billing.UserPlatformQuotaFlushIntervalMs = 1

	// A nil cache cannot be adapted to quotaUsageJournal, and a repository that
	// only satisfies UserPlatformQuotaRepository cannot be adapted to
	// quotaUsageBatchWriter. That is the deploy-time "enabled but components
	// missing" case: alert once and leave direct persistence in charge.
	flusher := NewUserPlatformQuotaUsageFlusher(cfg, nil, struct{ UserPlatformQuotaRepository }{})
	flusher.Start()

	select {
	case <-flusher.done:
	default:
		t.Fatal("flusher did not fall back when journal/writer were unavailable")
	}

	require.True(t, sink.ContainsMessage("ALERT: quota journal or writer unavailable; using direct persistence"),
		"missing fallback alert")
	require.Nil(t, flusher.cancel)

	flusher.Stop()
	flusher.Stop()
	require.Nil(t, flusher.cancel)
}

func TestT29AC70StopWithoutStartDoesNotDrain(t *testing.T) {
	sink, restore := captureStructuredLog(t)
	t.Cleanup(restore)

	cfg := &config.Config{}
	cfg.Billing.UserPlatformQuotaFlusherEnabled = true
	journal := &quotaJournalFake{events: []QuotaUsageEvent{{ID: "1-0", MS: 1, RowID: 7}}}
	writer := &quotaBatchFake{}
	flusher := NewUserPlatformQuotaUsageFlusher(cfg, journal, writer)

	flusher.Stop()

	select {
	case <-flusher.done:
	default:
		t.Fatal("Stop before Start must close the done channel without starting a worker")
	}
	require.Zero(t, journal.read)
	require.Zero(t, writer.calls)

	// Start after Stop must not resurrect a timer through sync.Once.
	flusher.Start()
	time.Sleep(20 * time.Millisecond)
	require.Zero(t, journal.read)
	require.Zero(t, writer.calls)
	require.False(t, sink.ContainsMessage("ALERT: final flush deadline; journal retained for restart"))
}

func TestT29AC70BacklogIsLoggedWhenDrainBudgetExhausted(t *testing.T) {
	sink, restore := captureStructuredLog(t)
	t.Cleanup(restore)

	cfg := &config.Config{}
	cfg.Billing.UserPlatformQuotaFlushBatchSize = 9000
	journal := &quotaJournalBatchFixture{remaining: 16*6000 + 3}
	flusher := NewUserPlatformQuotaUsageFlusher(cfg, journal, &quotaBatchFake{})

	flusher.drain(context.Background())

	require.Equal(t, 3, journal.remaining)
	require.EqualValues(t, 1, flusher.Stats()["flush_backlog"])
	require.True(t, sink.ContainsMessage("quota drain reached its work budget; remaining entries retained"),
		"exhausted drain budget must be logged, not only counted")
}

func TestT29AC70FullyDrainedWorkDoesNotLogBacklog(t *testing.T) {
	sink, restore := captureStructuredLog(t)
	t.Cleanup(restore)

	cfg := &config.Config{}
	cfg.Billing.UserPlatformQuotaFlushBatchSize = 9000
	journal := &quotaJournalBatchFixture{remaining: 17}
	flusher := NewUserPlatformQuotaUsageFlusher(cfg, journal, &quotaBatchFake{})

	flusher.drain(context.Background())

	require.Zero(t, journal.remaining)
	require.EqualValues(t, 0, flusher.Stats()["flush_backlog"])
	require.False(t, sink.ContainsMessage("quota drain reached its work budget; remaining entries retained"))
}

type t29CaptureFake struct {
	BillingCache
	captured, forRowCaptured bool
	captureErr, forRowErr    error
	calls, forRowCalls       int
	lastUserID, lastRowID    int64
	lastPlatform             string
	lastCost, lastForRowCost float64
}

func (c *t29CaptureFake) CaptureQuotaUsage(_ context.Context, userID int64, platform string, cost float64, _ time.Time, _ time.Duration) (bool, error) {
	c.calls++
	c.lastUserID, c.lastPlatform, c.lastCost = userID, platform, cost
	return c.captured, c.captureErr
}

func (c *t29CaptureFake) CaptureQuotaUsageForRow(_ context.Context, userID int64, platform string, cost float64, _ time.Time, _ time.Duration, rowID int64) (bool, error) {
	c.forRowCalls++
	c.lastRowID, c.lastForRowCost = rowID, cost
	return c.forRowCaptured, c.forRowErr
}

type t29QuotaRepoFake struct {
	UserPlatformQuotaRepository
	rec     *UserPlatformQuotaRecord
	loadErr error
	loads   int
	applies int
}

func (r *t29QuotaRepoFake) GetByUserPlatform(_ context.Context, _ int64, _ string) (*UserPlatformQuotaRecord, error) {
	r.loads++
	return r.rec, r.loadErr
}

func (r *t29QuotaRepoFake) ApplyQuotaUsage(context.Context, []QuotaUsageEvent) error {
	r.applies++
	return nil
}

func TestT29AC70HasLimitGuardWithoutProjection(t *testing.T) {
	enabledCfg := func() *config.Config {
		cfg := &config.Config{}
		cfg.Billing.UserPlatformQuotaFlusherEnabled = true
		return cfg
	}
	limit := 0.0

	t.Run("row without any limit suppresses direct write", func(t *testing.T) {
		capture := &t29CaptureFake{}
		repo := &t29QuotaRepoFake{rec: &UserPlatformQuotaRecord{RowID: 42, UserID: 1, Platform: "openai"}}
		svc := &BillingCacheService{cfg: enabledCfg(), cache: capture, userPlatformQuotaRepo: repo}

		require.True(t, svc.captureQuotaUsage(1, "openai", 0.5),
			"an existing row with no limits must be treated as handled so no direct DB write happens")
		require.Equal(t, 1, capture.calls)
		require.Zero(t, capture.forRowCalls, "no-limit row must not be journaled")
		require.Equal(t, 1, repo.loads)
	})

	t.Run("missing row suppresses direct write", func(t *testing.T) {
		capture := &t29CaptureFake{}
		repo := &t29QuotaRepoFake{rec: nil}
		svc := &BillingCacheService{cfg: enabledCfg(), cache: capture, userPlatformQuotaRepo: repo}

		require.True(t, svc.captureQuotaUsage(2, "gemini", 0.25))
		require.Zero(t, capture.forRowCalls)
		require.Equal(t, 1, repo.loads)
	})

	t.Run("limit row reloads identity and captures for that row", func(t *testing.T) {
		capture := &t29CaptureFake{forRowCaptured: true}
		repo := &t29QuotaRepoFake{rec: &UserPlatformQuotaRecord{RowID: 77, DailyLimitUSD: &limit}}
		svc := &BillingCacheService{cfg: enabledCfg(), cache: capture, userPlatformQuotaRepo: repo}

		require.True(t, svc.captureQuotaUsage(3, "anthropic", 0.75))
		require.Equal(t, 1, capture.calls)
		require.Equal(t, int64(3), capture.lastUserID)
		require.Equal(t, "anthropic", capture.lastPlatform)
		require.Equal(t, 1, capture.forRowCalls)
		require.Equal(t, int64(77), capture.lastRowID)
		require.Equal(t, 0.75, capture.lastForRowCost)
	})

	t.Run("limit row without persisted row id keeps direct write", func(t *testing.T) {
		capture := &t29CaptureFake{}
		repo := &t29QuotaRepoFake{rec: &UserPlatformQuotaRecord{RowID: 0, DailyLimitUSD: &limit}}
		svc := &BillingCacheService{cfg: enabledCfg(), cache: capture, userPlatformQuotaRepo: repo}

		require.False(t, svc.captureQuotaUsage(4, "openai", 1),
			"without a row identity the caller must keep the direct persistence path")
		require.Zero(t, capture.forRowCalls)
		require.Equal(t, 1, repo.loads)
	})

	t.Run("identity lookup failure keeps direct write", func(t *testing.T) {
		capture := &t29CaptureFake{}
		repo := &t29QuotaRepoFake{loadErr: errors.New("database unavailable")}
		svc := &BillingCacheService{cfg: enabledCfg(), cache: capture, userPlatformQuotaRepo: repo}

		require.False(t, svc.captureQuotaUsage(5, "openai", 1))
		require.Zero(t, capture.forRowCalls)
		require.Equal(t, 1, repo.loads)
	})

	t.Run("second capture failure is uncertain and does not fall back", func(t *testing.T) {
		sink, restore := captureStructuredLog(t)
		t.Cleanup(restore)
		before := userPlatformQuotaCaptureUncertain.Load()

		capture := &t29CaptureFake{forRowErr: errors.New("redis timeout after XADD")}
		repo := &t29QuotaRepoFake{rec: &UserPlatformQuotaRecord{RowID: 88, WeeklyLimitUSD: &limit}}
		svc := &BillingCacheService{cfg: enabledCfg(), cache: capture, userPlatformQuotaRepo: repo}

		require.True(t, svc.captureQuotaUsage(6, "openai", 2),
			"an indeterminate capture must not retry through direct persistence")
		require.Equal(t, 1, capture.forRowCalls)
		require.Equal(t, before+1, userPlatformQuotaCaptureUncertain.Load())
		require.True(t, sink.ContainsMessage("ALERT: uncertain quota journal capture (no direct retry)"),
			"uncertain capture must be alerted")
	})
}
