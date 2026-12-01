//go:build unit

package service

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAC19RefreshCycleDeadlinePreservesUnfinishedPage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		repo := &grokReconcileRepo{accounts: []Account{grokPoolAccount(1), grokPoolAccount(2), grokPoolAccount(3)}}
		// The first page succeeds. The next attempt reaches the cycle deadline
		// before its own deadline while another page is still available.
		refresher := &poolHealthRefresher{startDelays: []time.Duration{0, 10 * time.Second}}
		invalidator := &reconcileInvalidator{}
		svc := newGrokReconcileService(repo, refresher, invalidator)
		svc.cfg.CandidatePageSize = 1
		svc.cfg.CycleTimeoutSeconds = 2
		svc.cfg.AttemptTimeoutSeconds = 5
		svc.cfg.MaxRetries = 3

		started := time.Now()
		svc.processRefreshContext(t.Context())
		require.Equal(t, 2*time.Second, time.Since(started))
		require.EqualValues(t, 2, refresher.calls.Load())
		require.Equal(t, []int64{1}, repo.updatedCredIDs)
		require.Empty(t, repo.setErrorIDs)
		require.Equal(t, 1, invalidator.count())
		require.Len(t, repo.requests, 2)
		require.Zero(t, repo.requests[0].AfterID)
		require.EqualValues(t, 1, repo.requests[1].AfterID)
		require.EqualValues(t, 1, svc.candidateAfterID())

		svc.processRefreshContext(t.Context())
		require.Greater(t, len(repo.requests), 2)
		require.EqualValues(t, 1, repo.requests[2].AfterID, "the next cycle resumes the unfinished page")
		require.Equal(t, []int64{1, 2, 3}, repo.updatedCredIDs)
		require.Zero(t, svc.candidateAfterID())
	})
}

func TestAC19RefreshCycleHonorsRateAndConcurrencyAcrossPages(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const accountCount, pageSize, qps, concurrency = 205, 50, 20, 4
		repo := &grokReconcileRepo{}
		wantIDs := make([]int64, 0, accountCount)
		for id := int64(1); id <= accountCount; id++ {
			repo.accounts = append(repo.accounts, grokPoolAccount(id))
			wantIDs = append(wantIDs, id)
		}
		refresher := &poolHealthRefresher{delay: 180 * time.Millisecond}
		invalidator := &reconcileInvalidator{}
		svc := newGrokReconcileService(repo, refresher, invalidator)
		svc.cfg.CandidatePageSize = pageSize
		svc.cfg.ProviderQPS = qps
		svc.cfg.ProviderConcurrency = concurrency
		svc.cfg.CycleTimeoutSeconds = 30

		svc.processRefreshContext(t.Context())

		require.Len(t, repo.requests, 5)
		for page, request := range repo.requests {
			require.Equal(t, pageSize, request.Limit)
			require.EqualValues(t, page*pageSize, request.AfterID)
		}
		require.Len(t, refresher.startTimes, accountCount)
		for i := 1; i < len(refresher.startTimes); i++ {
			require.GreaterOrEqual(t, refresher.startTimes[i].Sub(refresher.startTimes[i-1]), time.Second/qps, "dispatch %d", i+1)
		}
		require.EqualValues(t, concurrency, refresher.maxActive.Load())
		require.Zero(t, refresher.active.Load())
		require.ElementsMatch(t, wantIDs, repo.updatedCredIDs)
		require.Equal(t, accountCount, invalidator.count())
		require.Empty(t, repo.setErrorIDs)
		require.Zero(t, svc.candidateAfterID())
	})
}
