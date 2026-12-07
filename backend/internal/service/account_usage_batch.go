package service

import (
	"context"
	"fmt"
	"maps"
	"sync"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const (
	MaxAccountUsageBatchIDs  = 100
	accountUsageBatchWorkers = 6
)

var (
	errAccountUsageBatchLimit = infraerrors.BadRequest("ACCOUNT_USAGE_BATCH_LIMIT", "too many account IDs in usage batch")
	// Apply the limit across simultaneous bulk calls, not just to each caller.
	accountUsageBatchSlots = make(chan struct{}, accountUsageBatchWorkers)
)

// GetUsageBatch loads configured account rows once and reuses the same usage
// dispatch as a single-account read. Provider-specific refresh preflights still
// apply. Item failures do not discard the other accounts' successful results.
func (s *AccountUsageService) GetUsageBatch(ctx context.Context, accountIDs []int64, force bool) (map[int64]*UsageInfo, map[int64]string, error) {
	if adminaccess.RestrictedFromContext(ctx) != nil {
		if len(accountIDs) > MaxAccountUsageBatchIDs {
			return nil, nil, fmt.Errorf("账户数量超过限制")
		}
		for _, id := range accountIDs {
			if id <= 0 {
				return nil, nil, fmt.Errorf("账户 ID 无效")
			}
		}
	}
	if len(accountIDs) > MaxAccountUsageBatchIDs {
		return nil, nil, errAccountUsageBatchLimit
	}
	usageByID := make(map[int64]*UsageInfo)
	errorsByID := make(map[int64]string)
	ids := make([]int64, 0, len(accountIDs))
	seen := make(map[int64]struct{}, len(accountIDs))
	for _, id := range accountIDs {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		if id <= 0 {
			errorsByID[id] = "invalid account ID"
			continue
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return usageByID, errorsByID, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	accounts, err := s.accountRepo.GetByIDs(ctx, ids)
	if err != nil {
		return nil, nil, infraerrors.InternalServer("ACCOUNT_USAGE_BATCH_LOAD_FAILED", "could not load accounts for usage batch")
	}
	accountsByID := make(map[int64]*Account, len(accounts))
	for _, account := range accounts {
		if account != nil {
			accountsByID[account.ID] = account
		}
	}
	if adminaccess.RestrictedFromContext(ctx) != nil {
		for _, id := range ids {
			if err := scopedAccountAccess(ctx, s.accountRepo, accountsByID[id], "accounts.usage.read", true); err != nil {
				return nil, nil, err
			}
		}
	}
	jobs := make(chan *Account, len(ids))
	for _, id := range ids {
		if account := accountsByID[id]; account != nil {
			jobs <- account
		} else {
			errorsByID[id] = "account not found"
		}
	}
	close(jobs)

	var wg sync.WaitGroup
	var resultMu sync.Mutex
	for range min(accountUsageBatchWorkers, len(jobs)) {
		wg.Go(func() {
			for account := range jobs {
				if ctx.Err() != nil {
					return
				}
				select {
				case accountUsageBatchSlots <- struct{}{}:
				case <-ctx.Done():
					return
				}
				usage, usageErr := func() (*UsageInfo, error) {
					defer func() { <-accountUsageBatchSlots }()
					if err := ctx.Err(); err != nil {
						return nil, err
					}
					// Match automatic single-cell reads even when the page refreshes.
					// An active Anthropic query remains an explicit per-account action.
					if account.IsAnthropicOAuthOrSetupToken() {
						return s.getPassiveUsageForAccount(ctx, account), nil
					}
					// Usage can replace Extra on the current request's account copy.
					local := *account
					local.Extra = maps.Clone(account.Extra)
					return s.getUsageForAccount(ctx, &local, force, false)
				}()
				resultMu.Lock()
				if usageErr != nil || usage == nil || usage.Error != "" {
					// Never send raw provider errors in a bulk response.
					errorsByID[account.ID] = "account usage unavailable"
				} else {
					usageByID[account.ID] = usage
				}
				resultMu.Unlock()
			}
		})
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	return usageByID, errorsByID, nil
}
