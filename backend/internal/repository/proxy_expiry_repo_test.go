//go:build unit

package repository

import (
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func expireRequestFixture(rebind bool, target *int64) service.ProxyExpireRequest {
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	return service.ProxyExpireRequest{
		ProxyID:           1,
		ExpectedExpiresAt: now.Add(-time.Minute),
		Now:               now,
		Rebind:            rebind,
		TargetProxyID:     target,
	}
}

// TestProxyExpiryAC223ZeroRowCASChangesNothing: a renewal makes the compare-and-set
// match no row. The transaction must not touch accounts and must report Marked=false.
func TestProxyExpiryAC223ZeroRowCASChangesNothing(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("UPDATE proxies SET status =")).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectRollback()

	repo := NewProxyExpiryRepository(db)
	target := int64(2)
	result, err := repo.ExpireProxy(context.Background(), expireRequestFixture(true, &target))
	require.NoError(t, err)
	require.False(t, result.Marked)
	require.Equal(t, int64(0), result.Rebound)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestProxyExpiryAC47RebindMovesAccountsAndRecordsOrigin: mark the proxy, then move
// its accounts in the same transaction. The rebind statement must record the origin
// proxy and enqueue one account_changed outbox event per moved account (AC74).
func TestProxyExpiryAC47RebindMovesAccountsAndRecordsOrigin(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("UPDATE proxies SET status =")).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta("proxy_fallback_origin_id = $2::bigint")).
		WillReturnResult(sqlmock.NewResult(0, 10))
	mock.ExpectCommit()

	repo := NewProxyExpiryRepository(db)
	target := int64(2)
	result, err := repo.ExpireProxy(context.Background(), expireRequestFixture(true, &target))
	require.NoError(t, err)
	require.True(t, result.Marked)
	require.Equal(t, int64(10), result.Rebound)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestProxyExpiryAC74OutboxIsPerAccountChange checks that the rebind statement writes
// the incremental account_changed outbox event, the same event used for single-account
// edits, and does not write a full-rebuild event.
func TestProxyExpiryAC74OutboxIsPerAccountChange(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("UPDATE proxies SET status =")).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO scheduler_outbox (event_type, account_id, group_id, payload)")).
		WithArgs(nil, int64(1), service.StatusActive, sqlmock.AnyArg(), service.SchedulerOutboxEventAccountChanged).
		WillReturnResult(sqlmock.NewResult(0, 10))
	mock.ExpectCommit()

	repo := NewProxyExpiryRepository(db)
	result, err := repo.ExpireProxy(context.Background(), expireRequestFixture(true, nil))
	require.NoError(t, err)
	require.True(t, result.Marked)
	require.Equal(t, int64(10), result.Rebound)
	require.NoError(t, mock.ExpectationsWereMet())
}
