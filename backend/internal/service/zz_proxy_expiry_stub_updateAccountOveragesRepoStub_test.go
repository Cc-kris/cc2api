//go:build unit

package service

import (
	"context"
	"time"
)

// stubs for updateAccountOveragesRepoStub: fake predates proxy expiry methods; not exercised by its tests.

func (r *updateAccountOveragesRepoStub) RestoreProxyFromFallbackOrigin(_ context.Context, _ int64, _ *int64, _ int64, _ time.Time) (bool, error) {
	return false, nil
}

func (r *updateAccountOveragesRepoStub) UpdateExpiryConfig(_ context.Context, _ int64, _ ProxyExpiryConfig) error {
	return nil
}
