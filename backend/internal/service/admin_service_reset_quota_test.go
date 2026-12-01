//go:build unit

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

// resetAccountQuotaRepoStub records exactly which account-repository mutation
// the explicit admin quota reset performs.
type resetAccountQuotaRepoStub struct {
	mockAccountRepoForGemini
	resetCalls int
	resetIDs   []int64
	resetErr   error
}

func (r *resetAccountQuotaRepoStub) ResetQuotaUsedAndClearRateLimitCooldown(_ context.Context, id int64) error {
	r.resetCalls++
	r.resetIDs = append(r.resetIDs, id)
	return r.resetErr
}

func TestResetAccountQuota_DelegatesToAtomicQuotaAndCooldownReset(t *testing.T) {
	repo := &resetAccountQuotaRepoStub{}
	svc := &adminServiceImpl{accountRepo: repo}

	require.NoError(t, svc.ResetAccountQuota(context.Background(), 42))
	require.Equal(t, 1, repo.resetCalls)
	require.Equal(t, []int64{42}, repo.resetIDs)
}

func TestResetAccountQuota_PropagatesAtomicRepositoryFailure(t *testing.T) {
	resetErr := errors.New("atomic reset failed")
	repo := &resetAccountQuotaRepoStub{resetErr: resetErr}
	svc := &adminServiceImpl{accountRepo: repo}

	err := svc.ResetAccountQuota(context.Background(), 42)

	require.ErrorIs(t, err, resetErr)
	require.Equal(t, 1, repo.resetCalls)
}
