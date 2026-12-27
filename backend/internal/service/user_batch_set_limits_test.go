package service

import (
	"context"
	"errors"
	"testing"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

type batchSetLimitsUserRepoStub struct {
	UserRepository
	calls       int
	userIDs     []int64
	concurrency *int
	rpmLimit    *int
	affected    int
	err         error
}

func (s *batchSetLimitsUserRepoStub) BatchUpdateLimits(_ context.Context, userIDs []int64, concurrency, rpmLimit *int) (int, error) {
	s.calls++
	s.userIDs = append([]int64(nil), userIDs...)
	if concurrency != nil {
		v := *concurrency
		s.concurrency = &v
	} else {
		s.concurrency = nil
	}
	if rpmLimit != nil {
		v := *rpmLimit
		s.rpmLimit = &v
	} else {
		s.rpmLimit = nil
	}
	return s.affected, s.err
}

type batchSetLimitsAuthCacheStub struct {
	userIDs []int64
}

func (s *batchSetLimitsAuthCacheStub) InvalidateAuthCacheByKey(context.Context, string) {}
func (s *batchSetLimitsAuthCacheStub) InvalidateAuthCacheByUserID(_ context.Context, userID int64) {
	s.userIDs = append(s.userIDs, userID)
}
func (s *batchSetLimitsAuthCacheStub) InvalidateAuthCacheByGroupID(context.Context, int64) {}

func TestBatchSetLimits_ServiceUpdatesAndInvalidatesAuthCache(t *testing.T) {
	concurrency := 3
	rpmLimit := 0
	repo := &batchSetLimitsUserRepoStub{affected: 5}
	invalidator := &batchSetLimitsAuthCacheStub{}
	svc := &adminServiceImpl{userRepo: repo, authCacheInvalidator: invalidator}

	affected, err := svc.BatchUpdateLimits(
		context.Background(),
		[]int64{1, 2, 0, 3, 2, 4, -1, 5},
		&concurrency,
		&rpmLimit,
	)

	require.NoError(t, err)
	require.Equal(t, 5, affected)
	require.Equal(t, []int64{1, 2, 3, 4, 5}, repo.userIDs)
	require.NotNil(t, repo.concurrency)
	require.Equal(t, 3, *repo.concurrency)
	require.NotNil(t, repo.rpmLimit)
	require.Equal(t, 0, *repo.rpmLimit)
	require.Equal(t, []int64{1, 2, 3, 4, 5}, invalidator.userIDs)
}

func TestBatchSetLimits_ServiceDoesNotInvalidateCacheOnRepoError(t *testing.T) {
	rpmLimit := 60
	repo := &batchSetLimitsUserRepoStub{err: errors.New("database unavailable")}
	invalidator := &batchSetLimitsAuthCacheStub{}
	svc := &adminServiceImpl{userRepo: repo, authCacheInvalidator: invalidator}

	affected, err := svc.BatchUpdateLimits(context.Background(), []int64{1, 2}, nil, &rpmLimit)

	require.EqualError(t, err, "database unavailable")
	require.Zero(t, affected)
	require.Empty(t, invalidator.userIDs)
}

func TestBatchSetLimits_ServiceRejectsMissingOrNegativeLimits(t *testing.T) {
	repo := &batchSetLimitsUserRepoStub{}
	svc := &adminServiceImpl{userRepo: repo, authCacheInvalidator: &batchSetLimitsAuthCacheStub{}}

	neg := -1
	for name, tc := range map[string]struct {
		concurrency *int
		rpmLimit    *int
	}{
		"both nil":             {nil, nil},
		"negative concurrency": {&neg, nil},
		"negative rpm_limit":   {nil, &neg},
	} {
		t.Run(name, func(t *testing.T) {
			affected, err := svc.BatchUpdateLimits(context.Background(), []int64{1}, tc.concurrency, tc.rpmLimit)
			require.Error(t, err)
			require.Equal(t, 400, infraerrors.Code(err))
			require.Zero(t, affected)
			require.Zero(t, repo.calls)
		})
	}
}
