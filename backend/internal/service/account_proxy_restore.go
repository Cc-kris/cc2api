package service

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// accountsWithFallbackOrigin is the repository capability needed to expand a
// restore request that names no account ids.
type accountsWithFallbackOrigin interface {
	ListAccountIDsWithFallbackOrigin(ctx context.Context, originProxyID int64) ([]int64, error)
}

var (
	ErrAccountNoProxyFallbackOrigin   = infraerrors.Conflict("ACCOUNT_NO_PROXY_FALLBACK_ORIGIN", "account has no original proxy to restore")
	ErrProxyFallbackOriginUnusable    = infraerrors.Conflict("PROXY_FALLBACK_ORIGIN_UNUSABLE", "original proxy is expired or deleted")
	ErrAccountProxyRestoreConflict    = infraerrors.Conflict("ACCOUNT_PROXY_RESTORE_CONFLICT", "account proxy changed during restore; reload and retry")
	ErrAccountProxyRestoreUnsupported = errors.New("account repository cannot list accounts by fallback origin")
)

// ErrProxyRestorePartiallyApplied reports a batch restore that moved some
// accounts before a non-conflict error stopped it. The response still lists
// what moved and what is left, so the operator retries only the remainder
// instead of re-sending the whole list.
func ErrProxyRestorePartiallyApplied(restored, remaining []int64) error {
	err := infraerrors.InternalServer("PROXY_RESTORE_PARTIALLY_APPLIED", "proxy restore stopped after moving some accounts; retry the remainder")
	return err.WithMetadata(map[string]string{
		"restored_ids":  joinInt64s(restored),
		"remaining_ids": joinInt64s(remaining),
	})
}

func joinInt64s(ids []int64) string {
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		parts = append(parts, strconv.FormatInt(id, 10))
	}
	return strings.Join(parts, ",")
}

// RestoreAccountProxy moves an account back to the proxy it was moved off by
// expiry fallback. The binding stays unchanged when the original proxy is
// expired or deleted.
func (s *adminServiceImpl) RestoreAccountProxy(ctx context.Context, accountID int64) (*Account, error) {
	account, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if account.ProxyFallbackOriginID == nil {
		return nil, ErrAccountNoProxyFallbackOrigin
	}

	origin, err := s.proxyRepo.GetByID(ctx, *account.ProxyFallbackOriginID)
	if err != nil {
		if errors.Is(err, ErrProxyNotFound) {
			return nil, ErrProxyFallbackOriginUnusable
		}
		return nil, err
	}
	now := time.Now()
	if origin.Status == StatusExpired || (origin.ExpiresAt != nil && !origin.ExpiresAt.After(now)) {
		return nil, ErrProxyFallbackOriginUnusable
	}

	restored, err := s.accountRepo.RestoreProxyFromFallbackOrigin(ctx, accountID, account.ProxyID, origin.ID, now)
	if err != nil {
		return nil, err
	}
	if !restored {
		return nil, ErrAccountProxyRestoreConflict
	}
	// V09-AC223: 探测快照的清理已并入仓库的 CAS 语句（与绑定变更同一事务）：
	// 只有 API Key 账号且代理真正变化时才删 `grok_billing_snapshot`，其它 extra 键保留。
	// 因此这里不再需要任何单独的清快照调用，也就不会出现
	// 「绑定已改、清快照失败」的半成功状态。
	return s.accountRepo.GetByID(ctx, accountID)
}

// RestoreAccountsByOriginProxy restores every account that still records
// originProxyID as the proxy it was moved off. V09-AC223 contract:
//   - the origin proxy must still exist and be usable, else 409 with zero writes;
//   - an explicit list is validated as a batch before any write, so one foreign
//     account id aborts the whole request;
//   - accounts that moved on since the list was taken are reported as skipped,
//     not as failures.
func (s *adminServiceImpl) RestoreAccountsByOriginProxy(ctx context.Context, originProxyID int64, accountIDs []int64) (restoredIDs, skippedIDs []int64, err error) {
	origin, err := s.proxyRepo.GetByID(ctx, originProxyID)
	if err != nil {
		if errors.Is(err, ErrProxyNotFound) {
			return nil, nil, ErrProxyFallbackOriginUnusable
		}
		return nil, nil, err
	}
	now := time.Now()
	if origin.Status == StatusExpired || (origin.ExpiresAt != nil && !origin.ExpiresAt.After(now)) {
		return nil, nil, ErrProxyFallbackOriginUnusable
	}

	if len(accountIDs) == 0 {
		accounts, ok := s.accountRepo.(accountsWithFallbackOrigin)
		if !ok {
			return nil, nil, ErrAccountProxyRestoreUnsupported
		}
		accountIDs, err = accounts.ListAccountIDsWithFallbackOrigin(ctx, originProxyID)
		if err != nil {
			return nil, nil, err
		}
	}

	// 显式列表先整批校验归属，任一账号不属于该原代理就整批失败、零写入。
	if len(accountIDs) > 0 {
		for _, accountID := range accountIDs {
			account, getErr := s.accountRepo.GetByID(ctx, accountID)
			if getErr != nil {
				if errors.Is(getErr, ErrAccountNotFound) {
					return nil, nil, infraerrors.NotFound("ACCOUNT_NOT_FOUND", "account not found")
				}
				return nil, nil, getErr
			}
			if account == nil || account.ProxyFallbackOriginID == nil || *account.ProxyFallbackOriginID != originProxyID {
				return nil, nil, infraerrors.BadRequest("ACCOUNT_PROXY_ORIGIN_MISMATCH", "account was not moved off this proxy")
			}
		}
	}

	restoredIDs = make([]int64, 0, len(accountIDs))
	skippedIDs = make([]int64, 0)
	for index, accountID := range accountIDs {
		if _, restoreErr := s.RestoreAccountProxy(ctx, accountID); restoreErr != nil {
			if errors.Is(restoreErr, ErrAccountProxyRestoreConflict) {
				skippedIDs = append(skippedIDs, accountID)
				continue
			}
			// 每账号的恢复自身是原子的，但整批不是：中途遇到非冲突错误时，
			// 前面的账号已经改完。把已改/未处理的清单挂进错误 metadata 返回，
			// 让调用方知道剩余哪些需要重试，而不是丢掉进度重来。
			remaining := append([]int64(nil), accountIDs[index:]...)
			return restoredIDs, skippedIDs, ErrProxyRestorePartiallyApplied(restoredIDs, remaining)
		}
		restoredIDs = append(restoredIDs, accountID)
	}
	return restoredIDs, skippedIDs, nil
}
