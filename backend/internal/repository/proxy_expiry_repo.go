package repository

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

type proxyExpiryRepository struct {
	db *sql.DB
}

// NewProxyExpiryRepository returns the SQL implementation of service.ProxyExpiryRepository.
func NewProxyExpiryRepository(sqlDB *sql.DB) service.ProxyExpiryRepository {
	return &proxyExpiryRepository{db: sqlDB}
}

func (r *proxyExpiryRepository) ListExpiredProxies(ctx context.Context, now time.Time, limit int) ([]service.Proxy, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, status, expires_at, fallback_mode, backup_proxy_id, expiry_warn_days
		FROM proxies
		WHERE deleted_at IS NULL
			AND expires_at IS NOT NULL
			AND expires_at <= $1
			AND status <> $2
		ORDER BY expires_at, id
		LIMIT $3`,
		now, service.StatusExpired, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	out := make([]service.Proxy, 0)
	for rows.Next() {
		var p service.Proxy
		var expiresAt sql.NullTime
		var fallbackMode sql.NullString
		var backup sql.NullInt64
		if err := rows.Scan(&p.ID, &p.Status, &expiresAt, &fallbackMode, &backup, &p.ExpiryWarnDays); err != nil {
			return nil, err
		}
		if expiresAt.Valid {
			t := expiresAt.Time
			p.ExpiresAt = &t
		}
		p.FallbackMode = fallbackMode.String
		if backup.Valid {
			id := backup.Int64
			p.BackupProxyID = &id
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (r *proxyExpiryRepository) GetFallbackNode(ctx context.Context, id int64) (service.ProxyFallbackNode, bool, error) {
	var node service.ProxyFallbackNode
	var expiresAt sql.NullTime
	var backup sql.NullInt64
	err := r.db.QueryRowContext(ctx, `
		SELECT id, status, expires_at, backup_proxy_id
		FROM proxies
		WHERE id = $1 AND deleted_at IS NULL`,
		id).Scan(&node.ID, &node.Status, &expiresAt, &backup)
	if err == sql.ErrNoRows {
		return service.ProxyFallbackNode{}, false, nil
	}
	if err != nil {
		return service.ProxyFallbackNode{}, false, err
	}
	if expiresAt.Valid {
		t := expiresAt.Time
		node.ExpiresAt = &t
	}
	if backup.Valid {
		bid := backup.Int64
		node.BackupProxyID = &bid
	}
	return node, true, nil
}

// ExpireProxy marks the proxy expired and rebinds its accounts in one transaction.
//
// The proxy update is a compare-and-set on expires_at. If an admin renewed the
// proxy after the scan read it, zero rows match, nothing is marked, and no
// account moves. The account rebind only matches accounts still bound to the
// proxy, so a concurrent run cannot move the same account twice. A proxy target
// is accepted only if it is still active and unexpired inside the transaction.
func (r *proxyExpiryRepository) ExpireProxy(ctx context.Context, req service.ProxyExpireRequest) (service.ProxyExpireResult, error) {
	var result service.ProxyExpireResult

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `
		UPDATE proxies SET status = $1, updated_at = NOW()
		WHERE id = $2
			AND deleted_at IS NULL
			AND status <> $1
			AND expires_at IS NOT NULL
			AND expires_at = $3
			AND expires_at <= $4`,
		service.StatusExpired, req.ProxyID, req.ExpectedExpiresAt, req.Now)
	if err != nil {
		return result, fmt.Errorf("mark proxy %d expired: %w", req.ProxyID, err)
	}
	marked, err := res.RowsAffected()
	if err != nil {
		return result, err
	}
	if marked == 0 {
		return result, nil
	}
	result.Marked = true

	if req.Rebind {
		var target any
		if req.TargetProxyID != nil {
			target = *req.TargetProxyID
		}
		res, err := tx.ExecContext(ctx, `
			WITH moved AS (
				UPDATE accounts
				SET proxy_id = $1::bigint,
					proxy_fallback_origin_id = $2::bigint,
					updated_at = NOW()
				WHERE deleted_at IS NULL
					AND proxy_id = $2::bigint
					AND (
						$1::bigint IS NULL
						OR EXISTS (
							SELECT 1 FROM proxies t
							WHERE t.id = $1::bigint
								AND t.deleted_at IS NULL
								AND t.status = $3
								AND (t.expires_at IS NULL OR t.expires_at > $4::timestamptz)
						)
					)
				RETURNING id
			)
			INSERT INTO scheduler_outbox (event_type, account_id, group_id, payload)
			SELECT $5, moved.id, NULL, NULL FROM moved`,
			target, req.ProxyID, service.StatusActive, req.Now, service.SchedulerOutboxEventAccountChanged)
		if err != nil {
			return result, fmt.Errorf("rebind accounts of proxy %d: %w", req.ProxyID, err)
		}
		rebound, err := res.RowsAffected()
		if err != nil {
			return result, err
		}
		result.Rebound = rebound
	}

	if err := tx.Commit(); err != nil {
		return service.ProxyExpireResult{}, err
	}
	return result, nil
}
