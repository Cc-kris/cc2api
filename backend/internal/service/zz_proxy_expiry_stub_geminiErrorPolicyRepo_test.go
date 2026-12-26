//go:build unit

package service

import (
	"context"
	"time"
)

// stubs for geminiErrorPolicyRepo: fake predates proxy expiry methods; not exercised by its tests.

func (r *geminiErrorPolicyRepo) RestoreProxyFromFallbackOrigin(_ context.Context, _ int64, _ *int64, _ int64, _ time.Time) (bool, error) {
	return false, nil
}

func (r *geminiErrorPolicyRepo) UpdateExpiryConfig(_ context.Context, _ int64, _ ProxyExpiryConfig) error {
	return nil
}
