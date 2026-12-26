package service

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

const proxyExpiryScanBatchSize = 100

// ProxyExpiryRepository persists proxy expiry transitions.
type ProxyExpiryRepository interface {
	// ListExpiredProxies returns not-deleted proxies whose expires_at is at or
	// before now and whose status is not yet 'expired'.
	ListExpiredProxies(ctx context.Context, now time.Time, limit int) ([]Proxy, error)
	// GetFallbackNode loads one proxy for backup-chain walking. ok is false when
	// the proxy is missing or deleted.
	GetFallbackNode(ctx context.Context, id int64) (node ProxyFallbackNode, ok bool, err error)
	// ExpireProxy runs one transaction: compare-and-set the proxy to 'expired' when
	// its expires_at still equals ExpectedExpiresAt, then, if Rebind is set, move
	// accounts still bound to it to TargetProxyID (nil means direct) and record
	// the original proxy in accounts.proxy_fallback_origin_id.
	ExpireProxy(ctx context.Context, req ProxyExpireRequest) (ProxyExpireResult, error)
}

// ProxyExpireRequest describes one expiry transition for a proxy.
type ProxyExpireRequest struct {
	ProxyID           int64
	ExpectedExpiresAt time.Time
	Now               time.Time
	Rebind            bool
	TargetProxyID     *int64
}

// ProxyExpireResult reports what one ExpireProxy transaction changed.
type ProxyExpireResult struct {
	// Marked is false when the compare-and-set found no matching row, for example
	// because an admin renewed the proxy concurrently. Nothing else is changed then.
	Marked bool
	// Rebound is the number of accounts moved to the target.
	Rebound int64
}

// ProxyExpiryRunStats summarizes one scan pass.
type ProxyExpiryRunStats struct {
	Expired   int
	Marked    int
	Rebound   int64
	Unchanged int
}

// ProxyExpiryService marks expired proxies and rebinds their accounts according
// to each proxy's fallback_mode. Only expiry triggers a rebind; probe failures do not.
type ProxyExpiryService struct {
	repo     ProxyExpiryRepository
	interval time.Duration
	now      func() time.Time

	stopCh   chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
}

func NewProxyExpiryService(repo ProxyExpiryRepository, interval time.Duration) *ProxyExpiryService {
	return &ProxyExpiryService{
		repo:     repo,
		interval: interval,
		now:      time.Now,
		stopCh:   make(chan struct{}),
	}
}

// Start runs RunOnce immediately and then every interval until Stop is called.
func (s *ProxyExpiryService) Start() {
	if s == nil || s.repo == nil || s.interval <= 0 {
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(s.interval)
		defer ticker.Stop()

		s.runScheduled()
		for {
			select {
			case <-ticker.C:
				s.runScheduled()
			case <-s.stopCh:
				return
			}
		}
	}()
}

func (s *ProxyExpiryService) Stop() {
	if s == nil {
		return
	}
	s.stopOnce.Do(func() {
		close(s.stopCh)
	})
	s.wg.Wait()
}

func (s *ProxyExpiryService) runScheduled() {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if _, err := s.RunOnce(ctx); err != nil {
		slog.Error("proxy expiry scan failed", "error", err)
	}
}

// RunOnce processes one batch of expired proxies. A failure on one proxy is
// logged and does not stop the rest of the batch.
func (s *ProxyExpiryService) RunOnce(ctx context.Context) (ProxyExpiryRunStats, error) {
	var stats ProxyExpiryRunStats
	now := s.now()

	expired, err := s.repo.ListExpiredProxies(ctx, now, proxyExpiryScanBatchSize)
	if err != nil {
		return stats, fmt.Errorf("list expired proxies: %w", err)
	}
	stats.Expired = len(expired)

	for i := range expired {
		proxy := expired[i]
		result, err := s.expireOne(ctx, proxy, now)
		if err != nil {
			slog.Error("proxy expiry failed", "proxy_id", proxy.ID, "error", err)
			continue
		}
		if result.Marked {
			stats.Marked++
		} else {
			stats.Unchanged++
		}
		stats.Rebound += result.Rebound
	}
	return stats, nil
}

func (s *ProxyExpiryService) expireOne(ctx context.Context, proxy Proxy, now time.Time) (ProxyExpireResult, error) {
	if proxy.ExpiresAt == nil {
		return ProxyExpireResult{}, fmt.Errorf("proxy %d has no expires_at", proxy.ID)
	}
	source := ProxyFallbackNode{
		ID:            proxy.ID,
		Status:        proxy.Status,
		ExpiresAt:     proxy.ExpiresAt,
		BackupProxyID: proxy.BackupProxyID,
	}

	var lookupErr error
	lookup := func(id int64) (ProxyFallbackNode, bool) {
		node, ok, err := s.repo.GetFallbackNode(ctx, id)
		if err != nil {
			lookupErr = err
			return ProxyFallbackNode{}, false
		}
		return node, ok
	}
	target, rebind := ResolveProxyFallbackTarget(source, proxy.FallbackMode, now, lookup)
	if lookupErr != nil {
		return ProxyExpireResult{}, fmt.Errorf("resolve fallback for proxy %d: %w", proxy.ID, lookupErr)
	}

	return s.repo.ExpireProxy(ctx, ProxyExpireRequest{
		ProxyID:           proxy.ID,
		ExpectedExpiresAt: *proxy.ExpiresAt,
		Now:               now,
		Rebind:            rebind,
		TargetProxyID:     target.ProxyID,
	})
}
