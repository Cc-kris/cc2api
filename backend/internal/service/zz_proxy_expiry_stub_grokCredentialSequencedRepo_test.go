//go:build unit

package service

import (
	"context"
	"time"
)

// stubs for grokCredentialSequencedRepo: fake predates proxy expiry methods; not exercised by its tests.

func (r *grokCredentialSequencedRepo) RestoreProxyFromFallbackOrigin(_ context.Context, _ int64, _ *int64, _ int64, _ time.Time) (bool, error) {
	return false, nil
}

func (r *grokCredentialSequencedRepo) UpdateExpiryConfig(_ context.Context, _ int64, _ ProxyExpiryConfig) error {
	return nil
}
