package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

type invalidBalanceFetcher struct{}

func (invalidBalanceFetcher) FetchQuota(_ context.Context, _ *Account) (*CNProviderQuotaSnapshot, error) {
	return &CNProviderQuotaSnapshot{State: "fresh", balanceInvalid: true}, nil
}

func TestCNQuotaInvalidBalanceKeepsStoredBalance(t *testing.T) {
	t.Parallel()

	prior := 12.5
	account := &Account{
		ID:       101,
		Platform: PlatformDeepSeek,
		Type:     AccountTypeAPIKey,
		Extra: map[string]any{
			CNQuotaSnapshotExtraKey: &CNProviderQuotaSnapshot{State: "fresh", Remaining: &prior},
		},
	}

	svc := NewCNProviderQuotaService(nil, invalidBalanceFetcher{})
	snap, err := svc.GetSnapshot(context.Background(), account, true)
	require.NoError(t, err)
	require.NotNil(t, snap.Remaining, "invalid balance must not clear the stored balance")
	require.InDelta(t, 12.5, *snap.Remaining, 1e-9)
}

func TestCNQuotaInvalidBalanceWithoutPriorStaysUnknown(t *testing.T) {
	t.Parallel()

	account := &Account{ID: 102, Platform: PlatformDeepSeek, Type: AccountTypeAPIKey}
	svc := NewCNProviderQuotaService(nil, invalidBalanceFetcher{})
	snap, err := svc.GetSnapshot(context.Background(), account, true)
	require.NoError(t, err)
	require.Nil(t, snap.Remaining)
}

func TestHasNonNumericFieldDetectsBadBalanceOnly(t *testing.T) {
	t.Parallel()

	require.True(t, hasNonNumericField(map[string]any{"balance": "n/a"}, "balance"))
	require.False(t, hasNonNumericField(map[string]any{"balance": nil}, "balance"))
	require.False(t, hasNonNumericField(map[string]any{"other": "x"}, "balance"))
}
