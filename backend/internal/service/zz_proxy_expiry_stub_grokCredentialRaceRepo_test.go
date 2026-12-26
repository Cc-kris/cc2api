//go:build unit

package service

import (
	"context"
	"time"
)

// stubs for grokCredentialRaceRepo: fake predates proxy expiry methods; not exercised by its tests.

func (r *grokCredentialRaceRepo) RestoreProxyFromFallbackOrigin(_ context.Context, _ int64, _ *int64, _ int64, _ time.Time) (bool, error) {
	return false, nil
}

func (r *grokCredentialRaceRepo) UpdateExpiryConfig(_ context.Context, _ int64, _ ProxyExpiryConfig) error {
	return nil
}
