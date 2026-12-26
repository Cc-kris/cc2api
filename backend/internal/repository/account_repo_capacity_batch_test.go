//go:build unit

package repository

import (
	"context"
	"regexp"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// TestListSchedulableCapacityByGroupIDsUsesOneQuery 证明 V09-AC145：多个分组的容量
// 投影由一条 SQL 取回，而不是每个分组一条查询，且过滤口径沿用本地账号表。
func TestListSchedulableCapacityByGroupIDsUsesOneQuery(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })
	repo := newAccountRepositoryWithSQL(client, db, nil)

	// 空输入与非正数分组不查库。
	rows, err := repo.ListSchedulableCapacityByGroupIDs(context.Background(), []int64{0, -1, 0})
	require.NoError(t, err)
	require.Empty(t, rows)

	// 语句必须按本地 schema 过滤：软删、状态、可调度，以及四个时间窗口和 Team 封禁。
	// 上游的 proxies join 与 owner_user_id 列不在本地 schema 中，不能出现。
	require.NotContains(t, schedulableCapacityByGroupIDsQuery, "owner_user_id")
	require.NotContains(t, schedulableCapacityByGroupIDsQuery, "proxies")
	require.Contains(t, schedulableCapacityByGroupIDsQuery, "openai_team_block_events")
	require.Contains(t, schedulableCapacityByGroupIDsQuery, "auto_pause_on_expired")

	mock.ExpectQuery(regexp.QuoteMeta(schedulableCapacityByGroupIDsQuery)).
		WithArgs("{3,1}", service.StatusActive, sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"group_id", "account_id", "concurrency", "extra"}).
			AddRow(int64(1), int64(10), 4, `{"max_sessions":2,"base_rpm":30}`).
			AddRow(int64(3), int64(11), 1, `null`))

	// 重复的分组只出现一次，三个分组仍然只发一条查询。
	rows, err = repo.ListSchedulableCapacityByGroupIDs(context.Background(), []int64{3, 1, 3})
	require.NoError(t, err)
	require.Equal(t, []service.GroupAccountCapacityRow{
		{GroupID: 1, AccountID: 10, Concurrency: 4, Extra: map[string]any{"max_sessions": float64(2), "base_rpm": float64(30)}},
		{GroupID: 3, AccountID: 11, Concurrency: 1},
	}, rows)
	require.NoError(t, mock.ExpectationsWereMet())
}
