//go:build unit

package service

import (
	"context"
	"time"
)

// stubs for tokenRefreshAccountRepo: fake predates proxy expiry methods; not exercised by its tests.

func (r *tokenRefreshAccountRepo) RestoreProxyFromFallbackOrigin(_ context.Context, _ int64, _ *int64, _ int64, _ time.Time) (bool, error) {
	return false, nil
}

func (r *tokenRefreshAccountRepo) UpdateExpiryConfig(_ context.Context, _ int64, _ ProxyExpiryConfig) error {
	return nil
}
