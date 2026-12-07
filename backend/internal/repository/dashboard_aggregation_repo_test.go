//go:build unit

package repository

import (
	"context"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
)

func TestDashboardAggregationRepository_CleanupUsageLogs_DropsExpiredPartitionsAndCleansBoundaryRows(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	repo := newDashboardAggregationRepositoryWithSQL(db)
	cutoff := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)

	// 1. isUsageLogsPartitioned -> true
	mock.ExpectQuery(`FROM pg_partitioned_table`).
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))

	// 2. dropUsageLogsPartitions lists partitions: 202609 (expired, unreferenced), 202610 (expired, referenced), 202611 (boundary)
	mock.ExpectQuery(`FROM pg_inherits`).
		WillReturnRows(sqlmock.NewRows([]string{"relname"}).
			AddRow("usage_logs_202609").
			AddRow("usage_logs_202610").
			AddRow("usage_logs_202611"))

	// 2a. 202609 has no referenced rows -> dropped
	mock.ExpectQuery(`FROM "usage_logs_202609" ul`).
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
	mock.ExpectExec(`DROP TABLE IF EXISTS "usage_logs_202609"`).
		WillReturnResult(sqlmock.NewResult(0, 0))

	// 2b. 202610 has referenced rows -> skipped
	mock.ExpectQuery(`FROM "usage_logs_202610" ul`).
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))

	// 3. cleanupUsageLogsBatches cleans expired rows in boundary partition using (tableoid, ctid) with FK guards
	mock.ExpectExec(`SELECT ul\.tableoid, ul\.ctid[\s\S]*usage_finance_records[\s\S]*usage_revenue_allocations[\s\S]*usage_cost_settlement_allocations[\s\S]*usage_upstream_attempts[\s\S]*ORDER BY ul\.created_at ASC, ul\.id ASC[\s\S]*WHERE \(tableoid, ctid\) IN \(SELECT tableoid, ctid FROM victims\)`).
		WithArgs(cutoff.UTC(), usageLogsCleanupBatchSize).
		WillReturnResult(sqlmock.NewResult(0, 42))

	err = repo.CleanupUsageLogs(context.Background(), cutoff)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestDashboardAggregationRepository_CleanupUsageLogs_NonPartitionedLoopsUntilShortBatch(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	repo := newDashboardAggregationRepositoryWithSQL(db)
	cutoff := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)

	// isUsageLogsPartitioned -> false
	mock.ExpectQuery(`FROM pg_partitioned_table`).
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))

	// First batch hits full batch size -> continues loop
	mock.ExpectExec(`WHERE \(tableoid, ctid\) IN \(SELECT tableoid, ctid FROM victims\)`).
		WithArgs(cutoff.UTC(), usageLogsCleanupBatchSize).
		WillReturnResult(sqlmock.NewResult(0, usageLogsCleanupBatchSize))

	// Second batch < batch size -> stops
	mock.ExpectExec(`WHERE \(tableoid, ctid\) IN \(SELECT tableoid, ctid FROM victims\)`).
		WithArgs(cutoff.UTC(), usageLogsCleanupBatchSize).
		WillReturnResult(sqlmock.NewResult(0, 5))

	err = repo.CleanupUsageLogs(context.Background(), cutoff)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}
