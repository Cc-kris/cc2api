package service

import (
	"context"
	"sync"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const MaxAccountBatchSize = 5000

func normalizeAccountBatchIDs(ids []int64) ([]int64, error) {
	unique := make([]int64, 0, min(len(ids), MaxAccountBatchSize))
	seen := make(map[int64]struct{}, min(len(ids), MaxAccountBatchSize))
	for _, id := range ids {
		if id <= 0 {
			return nil, infraerrors.BadRequest("ACCOUNT_BATCH_DELETE_IDS", "Account IDs must be positive")
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
		if len(unique) > MaxAccountBatchSize {
			return nil, infraerrors.BadRequest("ACCOUNT_BATCH_DELETE_LIMIT", "Select between 1 and 5000 accounts")
		}
	}
	if len(unique) == 0 {
		return nil, infraerrors.BadRequest("ACCOUNT_BATCH_DELETE_LIMIT", "Select between 1 and 5000 accounts")
	}
	return unique, nil
}

type AccountBatchDeleteResult struct {
	SucceededIDs  []int64          `json:"succeeded_ids"`
	FailedIDs     []int64          `json:"failed_ids"`
	FailedReasons map[int64]string `json:"failed_reasons"`
}

func (s *adminServiceImpl) BatchDeleteAccounts(ctx context.Context, ids []int64) (*AccountBatchDeleteResult, error) {
	if adminaccess.RestrictedFromContext(ctx) != nil {
		return nil, infraerrors.Forbidden("ACCOUNT_BATCH_DELETE_FORBIDDEN", "Batch deletion requires full administrator access")
	}
	unique, err := normalizeAccountBatchIDs(ids)
	if err != nil {
		return nil, err
	}

	// Preflight every target before the first write so missing or unauthorized
	// accounts cannot produce a partially applied batch.
	accounts, err := s.GetAccountsByIDs(ctx, unique)
	if err != nil {
		return nil, err
	}
	found := make(map[int64]struct{}, len(accounts))
	for _, account := range accounts {
		if account != nil {
			found[account.ID] = struct{}{}
		}
	}
	for _, id := range unique {
		if _, ok := found[id]; !ok {
			return nil, ErrAccountNotFound
		}
	}

	const batchSize, maxWorkers = 100, 4
	failures := make([]error, len(unique))
	jobs := make(chan int)
	var workers sync.WaitGroup
	for range min(maxWorkers, (len(unique)+batchSize-1)/batchSize) {
		workers.Go(func() {
			for start := range jobs {
				for i := start; i < min(start+batchSize, len(unique)); i++ {
					if err := ctx.Err(); err != nil {
						failures[i] = err
						continue
					}
					failures[i] = s.DeleteAccount(ctx, unique[i])
				}
			}
		})
	}
	for start := 0; start < len(unique); start += batchSize {
		jobs <- start
	}
	close(jobs)
	workers.Wait()

	result := &AccountBatchDeleteResult{SucceededIDs: []int64{}, FailedIDs: []int64{}, FailedReasons: map[int64]string{}}
	for i, id := range unique {
		if failures[i] == nil {
			result.SucceededIDs = append(result.SucceededIDs, id)
			continue
		}
		result.FailedIDs = append(result.FailedIDs, id)
		result.FailedReasons[id] = "Account deletion failed; retry this account"
	}
	return result, nil
}
