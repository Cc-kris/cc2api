//go:build unit

package service

import (
	"context"
	"time"
)

// stubs for mockGeminiProxyRepo: fake predates proxy expiry methods; not exercised by its tests.

func (r *mockGeminiProxyRepo) RestoreProxyFromFallbackOrigin(_ context.Context, _ int64, _ *int64, _ int64, _ time.Time) (bool, error) {
	return false, nil
}

func (r *mockGeminiProxyRepo) UpdateExpiryConfig(_ context.Context, _ int64, _ ProxyExpiryConfig) error {
	return nil
}
