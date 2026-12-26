//go:build unit

package service

import (
	"context"
	"time"
)

// stubs for grokCredentialUncommittedDeadlineRepo: fake predates proxy expiry methods; not exercised by its tests.

func (r *grokCredentialUncommittedDeadlineRepo) RestoreProxyFromFallbackOrigin(_ context.Context, _ int64, _ *int64, _ int64, _ time.Time) (bool, error) {
	return false, nil
}

func (r *grokCredentialUncommittedDeadlineRepo) UpdateExpiryConfig(_ context.Context, _ int64, _ ProxyExpiryConfig) error {
	return nil
}
