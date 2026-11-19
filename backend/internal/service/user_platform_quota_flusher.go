package service

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
)

// QuotaUsageEvent is an ordered Redis journal entry. RowID fences deletion and
// reconfiguration; an invalid entry must never change usage.
type QuotaUsageEvent struct {
	ID      string
	MS, Seq int64
	RowID   int64
	Cost    float64
	At      time.Time
	Invalid bool
}

type quotaUsageJournal interface {
	ReadQuotaUsage(context.Context, int) ([]QuotaUsageEvent, error)
	AckQuotaUsage(context.Context, []QuotaUsageEvent) error
}

type quotaUsageBatchWriter interface {
	ApplyQuotaUsage(context.Context, []QuotaUsageEvent) error
}

const (
	maxQuotaFlushBatch = 6000
	quotaFlushBudget   = 3 * time.Second
	quotaFlushBatches  = 16
)

// UserPlatformQuotaUsageFlusher replays a non-destructive ordered Redis journal.
// PG commits its cursor together with the absolute usage updates; losing an ACK
// (or restarting after commit) cannot double-apply the journal entries.
type UserPlatformQuotaUsageFlusher struct {
	cache                                                              quotaUsageJournal
	repo                                                               quotaUsageBatchWriter
	interval                                                           time.Duration
	batchSize                                                          int
	once, stopOnce                                                     sync.Once
	cancel                                                             context.CancelFunc
	done                                                               chan struct{}
	enabled                                                            bool
	flushSuccess, flushErrors, entries, invalid, backlog, latencyMaxMs atomic.Int64
}

func NewUserPlatformQuotaUsageFlusher(cfg *config.Config, cache BillingCache, repo UserPlatformQuotaRepository) *UserPlatformQuotaUsageFlusher {
	journal, _ := cache.(quotaUsageJournal)
	writer, _ := repo.(quotaUsageBatchWriter)
	interval := time.Duration(cfg.Billing.UserPlatformQuotaFlushIntervalMs) * time.Millisecond
	if interval <= 0 {
		interval = 2 * time.Second
	}
	batch := cfg.Billing.UserPlatformQuotaFlushBatchSize
	if batch <= 0 {
		batch = 1000
	}
	if batch > maxQuotaFlushBatch {
		batch = maxQuotaFlushBatch
	}
	return &UserPlatformQuotaUsageFlusher{cache: journal, repo: writer, interval: interval, batchSize: batch,
		enabled: cfg.Billing.UserPlatformQuotaFlusherEnabled, done: make(chan struct{})}
}

func (f *UserPlatformQuotaUsageFlusher) Start() {
	if f == nil {
		return
	}
	f.once.Do(func() {
		if !f.enabled || f.cache == nil || f.repo == nil {
			if f.enabled {
				logger.LegacyPrintf("quota_flusher", "ALERT: quota journal or writer unavailable; using direct persistence")
			}
			close(f.done)
			return
		}
		ctx, cancel := context.WithCancel(context.Background())
		f.cancel = cancel
		go func() {
			defer close(f.done)
			ticker := time.NewTicker(f.interval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					tick, cancel := context.WithTimeout(ctx, quotaFlushBudget)
					f.drain(tick)
					cancel()
				}
			}
		}()
	})
}

func (f *UserPlatformQuotaUsageFlusher) Stop() {
	if f == nil {
		return
	}
	f.stopOnce.Do(func() {
		// Do not start a periodic worker during cleanup if it was never started.
		f.once.Do(func() { close(f.done) })
		if f.cancel == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), quotaFlushBudget)
		defer cancel()
		f.cancel()
		select {
		case <-f.done:
			finished := make(chan struct{})
			go func() { defer close(finished); f.drain(ctx) }()
			select {
			case <-finished:
			case <-ctx.Done():
				logger.LegacyPrintf("quota_flusher", "ALERT: final flush deadline; unacknowledged journal retained for restart")
			}
		case <-ctx.Done():
			logger.LegacyPrintf("quota_flusher", "ALERT: final flush deadline; journal retained for restart")
		}
	})
}

func (f *UserPlatformQuotaUsageFlusher) drain(ctx context.Context) {
	for i := 0; i < quotaFlushBatches && ctx.Err() == nil; i++ {
		started := time.Now()
		events, err := f.cache.ReadQuotaUsage(ctx, f.batchSize)
		if err == nil && len(events) == 0 {
			return
		}
		if err == nil {
			err = ctx.Err()
		}
		if err == nil {
			err = f.repo.ApplyQuotaUsage(ctx, events)
			if err == nil {
				err = ctx.Err()
			}
			if err == nil {
				err = f.cache.AckQuotaUsage(ctx, events)
			}
		}
		ms := time.Since(started).Milliseconds()
		for old := f.latencyMaxMs.Load(); ms > old && !f.latencyMaxMs.CompareAndSwap(old, ms); old = f.latencyMaxMs.Load() {
		}
		if err != nil {
			f.flushErrors.Add(1)
			logger.LegacyPrintf("quota_flusher", "ALERT: quota batch retained for retry: %v", err)
			return
		}
		f.flushSuccess.Add(1)
		f.entries.Add(int64(len(events)))
		for _, event := range events {
			if event.Invalid || event.RowID == 0 {
				f.invalid.Add(1)
			}
		}
		if len(events) < f.batchSize {
			return
		}
	}
	f.backlog.Add(1)
	logger.LegacyPrintf("quota_flusher", "quota drain reached its work budget; remaining entries retained")
}

func (f *UserPlatformQuotaUsageFlusher) Stats() map[string]int64 {
	return map[string]int64{"flush_success": f.flushSuccess.Load(), "flush_error": f.flushErrors.Load(),
		"flush_batch_size": f.entries.Load(), "flush_invalid": f.invalid.Load(), "flush_backlog": f.backlog.Load(),
		"flush_latency_ms_max": f.latencyMaxMs.Load(), "capture_uncertain": userPlatformQuotaCaptureUncertain.Load()}
}

// QuotaUsageCapture separates a definitive no-op from an indeterminate response.
// A transport error may occur after Redis committed the operation; direct fallback
// in that case would count the event twice.
type QuotaUsageCapture interface {
	CaptureQuotaUsage(context.Context, int64, string, float64, time.Time, time.Duration) (bool, error)
}

type quotaUsageCaptureForRow interface {
	CaptureQuotaUsageForRow(context.Context, int64, string, float64, time.Time, time.Duration, int64) (bool, error)
}

func (s *BillingCacheService) captureQuotaUsage(userID int64, platform string, cost float64) bool {
	if s == nil || s.cfg == nil || !s.cfg.Billing.UserPlatformQuotaFlusherEnabled {
		return false
	}
	capture, ok := s.cache.(QuotaUsageCapture)
	if _, ok := s.userPlatformQuotaRepo.(quotaUsageBatchWriter); !ok {
		return false
	}
	if !ok {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), cacheWriteTimeout)
	defer cancel()
	ttl := time.Duration(s.cfg.Billing.UserPlatformQuotaCacheTTLSeconds) * time.Second
	at := time.Now()
	captured, err := capture.CaptureQuotaUsage(ctx, userID, platform, cost, at, ttl)
	if !captured && err == nil {
		if byRow, ok := capture.(quotaUsageCaptureForRow); ok {
			// Redis proved the first attempt did not write. Reload identity (not
			// usage) so a missing or expired projection need not force a DB write.
			rec, loadErr := s.userPlatformQuotaRepo.GetByUserPlatform(ctx, userID, platform)
			if loadErr == nil {
				if rec == nil || !rec.HasAnyLimit() {
					return true
				}
				if rec.RowID > 0 && ctx.Err() == nil {
					captured, err = byRow.CaptureQuotaUsageForRow(ctx, userID, platform, cost, at, ttl, rec.RowID)
				}
			}
		}
	}
	if err != nil {
		userPlatformQuotaCaptureUncertain.Add(1)
		logger.LegacyPrintf("service.billing_cache", "ALERT: uncertain quota journal capture (no direct retry) user=%d platform=%s cost=%f: %v", userID, platform, cost, err)
		return true
	}
	return captured
}

var userPlatformQuotaCaptureUncertain atomic.Int64
