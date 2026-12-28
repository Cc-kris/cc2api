package repository

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// sqlFragmentMatcher asserts that a fixed list of SQL fragments is present and
// captures the arguments so the test can prove the clear is conditional inside
// the same statement rather than a separate committed UPDATE.
type sqlFragmentMatcher struct {
	fragments []string
}

func (m sqlFragmentMatcher) Match(expectedSQL, actualSQL string) error {
	for _, fragment := range m.fragments {
		if !strings.Contains(actualSQL, fragment) {
			return &sqlFragmentMiss{fragment: fragment, actual: actualSQL}
		}
	}
	return nil
}

type sqlFragmentMiss struct{ fragment, actual string }

func (e *sqlFragmentMiss) Error() string {
	return "SQL is missing fragment " + e.fragment + "; got: " + e.actual
}

func newRestoreMock(t *testing.T, fragments ...string) (*accountRepository, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlFragmentMatcher{fragments: fragments}))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return newAccountRepositoryWithSQL(nil, db, nil), mock
}

// V09-AC223: the billing-probe snapshot clear is part of the same statement as
// the binding change, so a moved API-Key account can never keep a stale
// snapshot. The predicate is expressed in SQL (account type + binding actually
// changing), which is what these expectations pin down.
func TestRestoreProxyFromFallbackOriginClearsProbeInSameStatement(t *testing.T) {
	repo, mock := newRestoreMock(t,
		"UPDATE accounts AS a",
		"proxy_fallback_origin_id = NULL",
		"COALESCE(a.extra, '{}'::jsonb) - $8::text",
		"INSERT INTO scheduler_outbox (event_type, account_id, group_id, payload)",
	)

	now := time.Unix(1_800_000_000, 0)
	expectedProxyID := int64(9)
	mock.ExpectExec("restore").
		WithArgs(int64(3), int64(1), &expectedProxyID, service.StatusExpired, now, service.SchedulerOutboxEventAccountChanged, service.AccountTypeAPIKey, service.BillingProbeSnapshotExtraKey).
		WillReturnResult(sqlmock.NewResult(0, 1))

	restored, err := repo.RestoreProxyFromFallbackOrigin(context.Background(), 1, &expectedProxyID, 3, now)

	require.NoError(t, err)
	require.True(t, restored, "one row moved")
	require.NoError(t, mock.ExpectationsWereMet())
}

// A binding that is already the origin still clears the origin column but must
// not touch the snapshot: the SQL predicate keeps a.proxy_id IS DISTINCT FROM
// the origin as the gate, so the account type alone is not enough.
func TestRestoreProxyFromFallbackOriginSnapshotGateKeepsUnchangedBinding(t *testing.T) {
	repo, mock := newRestoreMock(t,
		"a.type = $7::text AND a.proxy_id IS DISTINCT FROM $1::bigint",
	)

	now := time.Unix(1_800_000_000, 0)
	expectedProxyID := int64(3)
	mock.ExpectExec("restore").
		WithArgs(int64(3), int64(1), &expectedProxyID, service.StatusExpired, now, service.SchedulerOutboxEventAccountChanged, service.AccountTypeAPIKey, service.BillingProbeSnapshotExtraKey).
		WillReturnResult(sqlmock.NewResult(0, 1))

	restored, err := repo.RestoreProxyFromFallbackOrigin(context.Background(), 1, &expectedProxyID, 3, now)

	require.NoError(t, err)
	require.True(t, restored)
	require.NoError(t, mock.ExpectationsWereMet())
}

// A conflict (CAS miss) reports false and must not be treated as an error.
func TestRestoreProxyFromFallbackOriginReturnsFalseOnCASMiss(t *testing.T) {
	repo, mock := newRestoreMock(t, "UPDATE accounts AS a")

	now := time.Unix(1_800_000_000, 0)
	var expectedProxyID *int64
	mock.ExpectExec("restore").
		WithArgs(int64(3), int64(1), expectedProxyID, service.StatusExpired, now, service.SchedulerOutboxEventAccountChanged, service.AccountTypeAPIKey, service.BillingProbeSnapshotExtraKey).
		WillReturnResult(sqlmock.NewResult(0, 0))

	restored, err := repo.RestoreProxyFromFallbackOrigin(context.Background(), 1, expectedProxyID, 3, now)

	require.NoError(t, err)
	require.False(t, restored, "a CAS miss reports no row moved")
	require.NoError(t, mock.ExpectationsWereMet())
}

// The clear must be behind the CASE guard: a bare `extra = ... - $8` would drop
// a valid snapshot for OAuth accounts and no-op restores.
func TestRestoreProxyStatementGuardsProbeClear(t *testing.T) {
	sqlText := restoreProxyFromFallbackOriginSQL

	require.Contains(t, sqlText, "a.type = $7::text AND a.proxy_id IS DISTINCT FROM $1::bigint",
		"the clear is gated on the account type and on the binding actually moving")
	require.Regexp(t, regexp.MustCompile(`CASE\s+WHEN a\.type = \$7::text AND a\.proxy_id IS DISTINCT FROM \$1::bigint\s+THEN COALESCE\(a\.extra, '\{\}'::jsonb\) - \$8::text - 'opencode_go_usage_snapshot'\s+ELSE a\.extra END`), sqlText,
		"both billing probe and opencode_go_usage_snapshot keys are subtracted only inside the guarded CASE branch")
	require.NotContains(t, sqlText, "opencode_go_usage_auto_refresh",
		"restoring proxy must preserve opencode_go_usage_auto_refresh")
}
