//go:build unit

package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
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
	sink, restore := captureStructuredLog(t)
	t.Cleanup(restore)
	journal := &quotaJournalFake{events: []QuotaUsageEvent{{RowID: 1}, {}}}
	writer := &quotaBatchFake{apply: func(context.Context) error { return errors.New("unavailable") }}
	flusher := NewUserPlatformQuotaUsageFlusher(&config.Config{}, journal, writer)
	flusher.drain(context.Background())
	require.Zero(t, journal.ack)
	require.Len(t, journal.events, 2)
	require.True(t, sink.ContainsMessage("ALERT: quota batch retained for retry: unavailable"), "missing apply failure alert")
	writer.apply = nil
	journal.ackErr = errors.New("lost acknowledgement")
	flusher.drain(context.Background())
	require.Equal(t, 1, journal.ack)
	require.Len(t, journal.events, 2)
	require.True(t, sink.ContainsMessage("ALERT: quota batch retained for retry: lost acknowledgement"), "missing ACK failure alert")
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

func TestQuotaFlusherStopBoundsBlockedWriter(t *testing.T) {
	for _, tc := range []struct {
		name      string
		periodic  bool
		wantErr   error
		wantAlert string
	}{
		{name: "final drain", wantErr: context.DeadlineExceeded, wantAlert: "ALERT: final flush deadline; unacknowledged journal retained for restart"},
		{name: "in-flight periodic drain", periodic: true, wantErr: context.Canceled, wantAlert: "ALERT: final flush deadline; journal retained for restart"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sink, restore := captureStructuredLog(t)
			t.Cleanup(restore)
			synctest.Test(t, func(t *testing.T) {
				cfg := &config.Config{}
				cfg.Billing.UserPlatformQuotaFlusherEnabled = true
				cfg.Billing.UserPlatformQuotaFlushIntervalMs = 99_999
				if tc.periodic {
					cfg.Billing.UserPlatformQuotaFlushIntervalMs = 1
				}
				event := QuotaUsageEvent{ID: "1-0", MS: 1, RowID: 7}
				journal := &quotaJournalFake{events: []QuotaUsageEvent{event}}
				entered := make(chan context.Context, 2)
				release := make(chan struct{})
				unblock := sync.OnceFunc(func() { close(release) })
				defer unblock()
				writer := &quotaBatchFake{apply: func(ctx context.Context) error {
					entered <- ctx
					<-release // simulate an apply that returns success despite cancellation
					return nil
				}}
				f := NewUserPlatformQuotaUsageFlusher(cfg, journal, writer)
				f.Start()

				var applyCtx context.Context
				if tc.periodic {
					select {
					case applyCtx = <-entered:
					case <-time.After(time.Second):
						t.Fatal("periodic writer did not start")
					}
				}
				started := time.Now()
				stopped := make(chan struct{})
				go func() { f.Stop(); close(stopped) }()
				select {
				case <-stopped:
				case <-time.After(quotaFlushBudget + time.Second):
					t.Fatal("Stop waited beyond its budget for a blocked writer")
				}
				require.Equal(t, quotaFlushBudget, time.Since(started))
				require.True(t, sink.ContainsMessage(tc.wantAlert), "missing shutdown retention alert")
				if !tc.periodic {
					select {
					case applyCtx = <-entered:
					default:
						t.Fatal("final writer did not start")
					}
				}
				require.ErrorIs(t, applyCtx.Err(), tc.wantErr)
				unblock()
				synctest.Wait()
				require.Equal(t, 1, writer.calls, "shutdown must not overlap the periodic drain")
				require.Zero(t, journal.ack, "a late apply must not ACK after cancellation")
				require.Equal(t, []QuotaUsageEvent{event}, journal.events)
				require.EqualValues(t, 1, f.Stats()["flush_error"])
			})
		})
	}
}

type quotaJournalBatchFixture struct {
	BillingCache
	remaining int
	requests  []int
	acked     []int
}

func (j *quotaJournalBatchFixture) ReadQuotaUsage(_ context.Context, batchSize int) ([]QuotaUsageEvent, error) {
	j.requests = append(j.requests, batchSize)
	events := make([]QuotaUsageEvent, min(batchSize, j.remaining))
	for i := range events {
		events[i].RowID = 7
	}
	return events, nil
}

func (j *quotaJournalBatchFixture) AckQuotaUsage(_ context.Context, events []QuotaUsageEvent) error {
	j.acked = append(j.acked, len(events))
	j.remaining -= len(events)
	return nil
}

func TestQuotaFlusherActualBatchAndPerDrainBudget(t *testing.T) {
	cfg := &config.Config{}
	cfg.Billing.UserPlatformQuotaFlushBatchSize = 9000
	journal := &quotaJournalBatchFixture{remaining: 16*6000 + 3}
	writer := &quotaBatchFake{}
	f := NewUserPlatformQuotaUsageFlusher(cfg, journal, writer)

	f.drain(context.Background())
	require.Equal(t, 3, journal.remaining)
	require.Len(t, journal.requests, 16)
	require.Len(t, journal.acked, 16)
	for i := range journal.requests {
		require.Equal(t, 6000, journal.requests[i])
		require.Equal(t, 6000, journal.acked[i])
	}
	require.Equal(t, 16, writer.calls)
	require.EqualValues(t, 1, f.Stats()["flush_backlog"])
	require.EqualValues(t, 96000, f.Stats()["flush_batch_size"])

	f.drain(context.Background())
	require.Zero(t, journal.remaining)
	require.Equal(t, 17, writer.calls)
	require.Equal(t, 3, journal.acked[16])
	require.EqualValues(t, 96003, f.Stats()["flush_batch_size"])
}

func TestQuotaFlusherRetainsUnacknowledgedBatchWhenCanceledAfterApply(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	journal := &quotaJournalFake{events: []QuotaUsageEvent{{RowID: 7}}}
	writer := &quotaBatchFake{apply: func(context.Context) error { cancel(); return nil }}
	f := NewUserPlatformQuotaUsageFlusher(&config.Config{}, journal, writer)

	f.drain(ctx)
	require.Equal(t, 1, writer.calls)
	require.Zero(t, journal.ack)
	require.Len(t, journal.events, 1)
	require.EqualValues(t, 1, f.Stats()["flush_error"])

	writer.apply = nil
	f.drain(context.Background())
	require.Equal(t, 2, writer.calls)
	require.Equal(t, 1, journal.ack)
	require.Empty(t, journal.events)
	require.EqualValues(t, 1, f.Stats()["flush_success"])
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
