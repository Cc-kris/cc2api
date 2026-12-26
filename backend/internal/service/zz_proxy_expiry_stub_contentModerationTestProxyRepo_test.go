package service

import (
	"context"
	"time"
)

// stubs for contentModerationTestProxyRepo: fake predates proxy expiry methods; not exercised by its tests.

func (r *contentModerationTestProxyRepo) RestoreProxyFromFallbackOrigin(_ context.Context, _ int64, _ *int64, _ int64, _ time.Time) (bool, error) {
	return false, nil
}

func (r *contentModerationTestProxyRepo) UpdateExpiryConfig(_ context.Context, _ int64, _ ProxyExpiryConfig) error {
	return nil
}
