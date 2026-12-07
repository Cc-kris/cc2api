package repository

import (
	"context"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/stretchr/testify/require"
)

type opsStatsQueryCapture struct {
	queries *[]string
}

func (m opsStatsQueryCapture) Match(expectedSQL, actualSQL string) error {
	if m.queries != nil {
		*m.queries = append(*m.queries, actualSQL)
	}
	return sqlmock.QueryMatcherRegexp.Match(expectedSQL, actualSQL)
}

func TestAccountRepository_ListOpsAccountsForStats_SelectiveFieldsAndFilters(t *testing.T) {
	var captured []string
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(opsStatsQueryCapture{queries: &captured}))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	repo := newAccountRepositoryWithSQL(client, db, nil)

	now := time.Now().UTC().Truncate(time.Second)
	resetAt := now.Add(5 * time.Minute)
	overloadUntil := now.Add(2 * time.Minute)
	tempUntil := now.Add(10 * time.Minute)
	groupID := int64(42)

	accountRows := sqlmock.NewRows([]string{
		"id",
		"name",
		"platform",
		"concurrency",
		"load_factor",
		"status",
		"error_message",
		"schedulable",
		"rate_limit_reset_at",
		"overload_until",
		"temp_unschedulable_until",
	}).
		AddRow(int64(10), "acc-10", "openai", 5, 3, "active", "", true, resetAt, nil, nil).
		AddRow(int64(20), "acc-20", "openai", 8, nil, "error", "upstream err", false, nil, overloadUntil, tempUntil)

	mock.ExpectQuery(`SELECT .* FROM "accounts"`).
		WithArgs("openai", groupID).
		WillReturnRows(accountRows)

	mock.ExpectQuery(`SELECT .* FROM "account_groups"`).
		WithArgs(int64(10), int64(20)).
		WillReturnRows(sqlmock.NewRows([]string{"account_id", "group_id", "priority", "created_at"}))

	accounts, err := repo.ListOpsAccountsForStats(context.Background(), "  openai  ", &groupID)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
	require.Len(t, accounts, 2)

	// Verify returned accounts retain exact ID order and 11 stat fields.
	require.Equal(t, int64(10), accounts[0].ID)
	require.Equal(t, "acc-10", accounts[0].Name)
	require.Equal(t, "openai", accounts[0].Platform)
	require.Equal(t, 5, accounts[0].Concurrency)
	require.NotNil(t, accounts[0].LoadFactor)
	require.Equal(t, 3, *accounts[0].LoadFactor)
	require.Equal(t, "active", accounts[0].Status)
	require.True(t, accounts[0].Schedulable)
	require.NotNil(t, accounts[0].RateLimitResetAt)
	require.Empty(t, accounts[0].Credentials)
	require.Empty(t, accounts[0].Extra)

	require.Equal(t, int64(20), accounts[1].ID)
	require.Equal(t, "acc-20", accounts[1].Name)
	require.Equal(t, "error", accounts[1].Status)
	require.Equal(t, "upstream err", accounts[1].ErrorMessage)
	require.False(t, accounts[1].Schedulable)
	require.NotNil(t, accounts[1].OverloadUntil)
	require.NotNil(t, accounts[1].TempUnschedulableUntil)

	// Inspect generated SQL: must project only the 11 stat columns, filter by
	// platform and group in DB, and sort stably by id ASC.
	require.GreaterOrEqual(t, len(captured), 1)
	accountSQL := captured[0]
	selectClause := accountSQL
	if idx := strings.Index(strings.ToUpper(accountSQL), " FROM "); idx > 0 {
		selectClause = accountSQL[:idx]
	}

	expectedCols := []string{
		"id",
		"name",
		"platform",
		"concurrency",
		"load_factor",
		"status",
		"error_message",
		"schedulable",
		"rate_limit_reset_at",
		"overload_until",
		"temp_unschedulable_until",
	}
	for _, col := range expectedCols {
		require.Contains(t, selectClause, col, "expected column %q in SELECT projection", col)
	}
	// Must NOT select sensitive credentials, extra JSON, or finance fields.
	for _, forbidden := range []string{"credentials", "extra", "proxy_id", "current_finance_profile_id", "api_key"} {
		require.NotContains(t, selectClause, forbidden, "SELECT projection must not load %q", forbidden)
	}

	require.Contains(t, accountSQL, `"platform" = $1`)
	require.Contains(t, accountSQL, `"account_groups"`)
	require.Contains(t, accountSQL, `"group_id" = $2`)
	require.Contains(t, accountSQL, `ORDER BY "accounts"."id" ASC`)
}

func TestAccountRepository_ListOpsAccountsForStats_NilClientReturnsEmpty(t *testing.T) {
	var nilRepo *accountRepository
	accounts, err := nilRepo.ListOpsAccountsForStats(context.Background(), "openai", nil)
	require.NoError(t, err)
	require.Empty(t, accounts)

	emptyRepo := &accountRepository{}
	accounts, err = emptyRepo.ListOpsAccountsForStats(context.Background(), "", nil)
	require.NoError(t, err)
	require.Empty(t, accounts)
}
