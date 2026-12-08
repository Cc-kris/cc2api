package service

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/stretchr/testify/require"
)

type opsStatsSelectiveAccountRepoStub struct {
	AccountRepository
	statsCalls    int
	listCalls     int
	lastPlatform  string
	lastGroupID   *int64
	returnedAccts []Account
}

func (r *opsStatsSelectiveAccountRepoStub) ListOpsAccountsForStats(_ context.Context, platformFilter string, groupIDFilter *int64) ([]Account, error) {
	r.statsCalls++
	r.lastPlatform = platformFilter
	r.lastGroupID = groupIDFilter
	return r.returnedAccts, nil
}

func (r *opsStatsSelectiveAccountRepoStub) ListWithFilters(_ context.Context, _ pagination.PaginationParams, _, _, _, _ string, _ int64, _ string) ([]Account, *pagination.PaginationResult, error) {
	r.listCalls++
	return nil, &pagination.PaginationResult{Total: 0}, nil
}

type opsStatsFallbackAccountRepoStub struct {
	AccountRepository
	listCalls     int
	lastPlatform  string
	lastGroupID   int64
	returnedAccts []Account
}

func (r *opsStatsFallbackAccountRepoStub) ListWithFilters(_ context.Context, params pagination.PaginationParams, platform, _, _, _ string, groupID int64, _ string) ([]Account, *pagination.PaginationResult, error) {
	r.listCalls++
	r.lastPlatform = platform
	r.lastGroupID = groupID
	if params.Page > 1 {
		return nil, &pagination.PaginationResult{Total: int64(len(r.returnedAccts))}, nil
	}
	return r.returnedAccts, &pagination.PaginationResult{Total: int64(len(r.returnedAccts))}, nil
}

func TestOpsService_ConcurrencyAndAvailabilityUseSelectiveStatsRepo(t *testing.T) {
	groupID := int64(7)
	grp := &Group{ID: groupID, Name: "vip", Platform: "openai"}
	repo := &opsStatsSelectiveAccountRepoStub{
		returnedAccts: []Account{
			{
				ID:          101,
				Name:        "acc-101",
				Platform:    "openai",
				Concurrency: 4,
				Status:      StatusActive,
				Schedulable: true,
				Groups:      []*Group{grp},
			},
		},
	}

	svc := NewOpsService(nil, nil, nil, repo, nil, nil, nil, nil, nil, nil, nil)

	pConc, gConc, aConc, _, err := svc.GetConcurrencyStats(context.Background(), "openai", &groupID)
	require.NoError(t, err)
	require.Equal(t, 1, repo.statsCalls)
	require.Zero(t, repo.listCalls)
	require.Equal(t, "openai", repo.lastPlatform)
	require.NotNil(t, repo.lastGroupID)
	require.Equal(t, groupID, *repo.lastGroupID)
	require.Contains(t, pConc, "openai")
	require.Contains(t, gConc, groupID)
	require.Contains(t, aConc, int64(101))

	pAvail, gAvail, aAvail, _, err := svc.GetAccountAvailabilityStats(context.Background(), "openai", &groupID)
	require.NoError(t, err)
	require.Equal(t, 2, repo.statsCalls)
	require.Zero(t, repo.listCalls)
	require.Contains(t, pAvail, "openai")
	require.Equal(t, int64(1), pAvail["openai"].AvailableCount)
	require.Contains(t, gAvail, groupID)
	require.Contains(t, aAvail, int64(101))
}

func TestOpsService_FallbackPaginationPassesGroupFilter(t *testing.T) {
	groupID := int64(9)
	grp := &Group{ID: groupID, Name: "pro", Platform: "anthropic"}
	repo := &opsStatsFallbackAccountRepoStub{
		returnedAccts: []Account{
			{
				ID:          201,
				Name:        "acc-201",
				Platform:    "anthropic",
				Concurrency: 2,
				Status:      StatusActive,
				Schedulable: true,
				Groups:      []*Group{grp},
			},
		},
	}

	svc := NewOpsService(nil, nil, nil, repo, nil, nil, nil, nil, nil, nil, nil)

	_, _, aConc, _, err := svc.GetConcurrencyStats(context.Background(), "anthropic", &groupID)
	require.NoError(t, err)
	require.Equal(t, 1, repo.listCalls)
	require.Equal(t, "anthropic", repo.lastPlatform)
	require.Equal(t, groupID, repo.lastGroupID)
	require.Contains(t, aConc, int64(201))

	_, _, aAvail, _, err := svc.GetAccountAvailabilityStats(context.Background(), "anthropic", &groupID)
	require.NoError(t, err)
	require.Equal(t, 2, repo.listCalls)
	require.Equal(t, "anthropic", repo.lastPlatform)
	require.Equal(t, groupID, repo.lastGroupID)
	require.Contains(t, aAvail, int64(201))
}
