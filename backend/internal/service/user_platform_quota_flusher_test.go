//go:build unit

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type quotaJournalFake struct {
	BillingCache
	events                      []QuotaUsageEvent
	read, ack, captureCalls     int
	ackErr, readErr, captureErr error
	captured                    bool
}

func (j *quotaJournalFake) ReadQuotaUsage(_ context.Context, _ int) ([]QuotaUsageEvent, error) {
	j.read++
	return j.events, j.readErr
}
func (j *quotaJournalFake) AckQuotaUsage(_ context.Context, _ []QuotaUsageEvent) error {
	j.ack++
	if j.ackErr == nil {
		j.events = nil
	}
	return j.ackErr
}
func (j *quotaJournalFake) CaptureQuotaUsage(_ context.Context, _ int64, _ string, _ float64, _ time.Time, _ time.Duration) (bool, error) {
	j.captureCalls++
	return j.captured, j.captureErr
}

type quotaBatchFake struct {
	UserPlatformQuotaRepository
	calls int
	apply func(context.Context) error
}

func (q *quotaBatchFake) ApplyQuotaUsage(ctx context.Context, _ []QuotaUsageEvent) error {
	q.calls++
	if q.apply != nil {
		return q.apply(ctx)
	}
	return nil
}

func TestQuotaFlusherDisabledAndBatchDefaults(t *testing.T) {
	cfg := &config.Config{}
	journal := &quotaJournalFake{events: []QuotaUsageEvent{{RowID: 1}}}
	repo := &quotaBatchFake{}
	flusher := NewUserPlatformQuotaUsageFlusher(cfg, journal, repo)
	require.Equal(t, 2*time.Second, flusher.interval)
	require.Equal(t, 1000, flusher.batchSize)
	flusher.Start()
	flusher.Stop()
	flusher.Stop()
	require.Zero(t, journal.read)
	require.Zero(t, repo.calls)
	cfg.Billing.UserPlatformQuotaFlushBatchSize = 9000
	require.Equal(t, 6000, NewUserPlatformQuotaUsageFlusher(cfg, journal, repo).batchSize)
}

func TestQuotaFlusherRetainsUntilCommitAndAck(t *testing.T) {
	journal := &quotaJournalFake{events: []QuotaUsageEvent{{RowID: 1}, {}}}
	writer := &quotaBatchFake{apply: func(context.Context) error { return errors.New("unavailable") }}
	flusher := NewUserPlatformQuotaUsageFlusher(&config.Config{}, journal, writer)
	flusher.drain(context.Background())
	require.Zero(t, journal.ack)
	require.Len(t, journal.events, 2)
	writer.apply = nil
	journal.ackErr = errors.New("lost acknowledgement")
	flusher.drain(context.Background())
	require.Equal(t, 1, journal.ack)
	require.Len(t, journal.events, 2)
	journal.ackErr = nil
	flusher.drain(context.Background())
	require.Equal(t, int64(2), flusher.Stats()["flush_error"])
	require.Equal(t, int64(1), flusher.Stats()["flush_invalid"])
	require.Empty(t, journal.events)
}

func TestQuotaFlusherFinalDrainBudgetAndIdempotentStop(t *testing.T) {
	cfg := &config.Config{}
	cfg.Billing.UserPlatformQuotaFlusherEnabled = true
	cfg.Billing.UserPlatformQuotaFlushIntervalMs = 99_999
	journal := &quotaJournalFake{events: []QuotaUsageEvent{{RowID: 1}}}
	writer := &quotaBatchFake{apply: func(ctx context.Context) error {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > quotaFlushBudget {
			t.Errorf("missing shutdown deadline")
		}
		return nil
	}}
	flusher := NewUserPlatformQuotaUsageFlusher(cfg, journal, writer)
	flusher.Start()
	flusher.Stop()
	flusher.Stop()
	require.Equal(t, 1, writer.calls)
	require.Equal(t, 1, journal.ack)
}

func TestQuotaCaptureOnlySuppressesDirectWriteWhenHandledOrUncertain(t *testing.T) {
	cfg := &config.Config{}
	journal := &quotaJournalFake{}
	s := &BillingCacheService{cfg: cfg, cache: journal, userPlatformQuotaRepo: &quotaBatchFake{}}
	require.False(t, s.captureQuotaUsage(1, "openai", 1))
	require.Zero(t, journal.captureCalls)
	cfg.Billing.UserPlatformQuotaFlusherEnabled = true
	require.False(t, s.captureQuotaUsage(1, "openai", 1))
	journal.captured = true
	require.True(t, s.captureQuotaUsage(1, "openai", 1))
	journal.captured = false
	journal.captureErr = errors.New("read timeout")
	before := userPlatformQuotaCaptureUncertain.Load()
	require.True(t, s.captureQuotaUsage(1, "openai", 1))
	require.Equal(t, before+1, userPlatformQuotaCaptureUncertain.Load())
}
