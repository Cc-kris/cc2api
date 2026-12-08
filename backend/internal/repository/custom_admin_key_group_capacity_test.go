//go:build unit

package repository

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

func TestListScopedAdminCapacityGroupIDsScopesInSQL(t *testing.T) {
	matcher := sqlmock.QueryMatcherFunc(func(_, actual string) error {
		if !strings.Contains(actual, `"deleted_at" IS NULL`) || !strings.Contains(actual, `"status"`) {
			return fmt.Errorf("缺少活跃分组过滤: %s", actual)
		}
		if !strings.Contains(actual, `"platform"`) || !strings.Contains(actual, `"id"`) || !strings.Contains(actual, " OR ") {
			return fmt.Errorf("缺少按规则拼接的分组/平台范围过滤: %s", actual)
		}
		return nil
	})
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(matcher))
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	defer func() { _ = client.Close() }()
	repo := newGroupRepositoryWithSQL(client, db)

	// 缺少受限身份必须拒绝
	_, err = repo.ListScopedAdminCapacityGroupIDs(context.Background())
	require.Equal(t, 403, infraerrors.Code(err))

	// 无 groups.capacity.read 权限返回空切片且不查库
	emptyCtx := adminaccess.WithPrincipal(context.Background(), &adminaccess.Principal{
		Policy: adminaccess.Policy{Rules: []adminaccess.Rule{{Permissions: []string{"groups.list.read"}, GroupIDs: []int64{1}}}},
	})
	ids, err := repo.ListScopedAdminCapacityGroupIDs(emptyCtx)
	require.NoError(t, err)
	require.Empty(t, ids)

	// 多条规则在 SQL 中以 OR 组合，各规则内部 AND 约束分组和平台
	mock.ExpectQuery("capacity").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1).AddRow(5))
	p := &adminaccess.Principal{Policy: adminaccess.Policy{Rules: []adminaccess.Rule{
		{Permissions: []string{"groups.capacity.read"}, GroupIDs: []int64{1}, Platforms: []string{"openai"}},
		{Permissions: []string{"groups.capacity.read"}, GroupIDs: []int64{5}, Platforms: []string{"anthropic"}},
	}}}
	ids, err = repo.ListScopedAdminCapacityGroupIDs(adminaccess.WithPrincipal(context.Background(), p))
	require.NoError(t, err)
	require.Equal(t, []int64{1, 5}, ids)
	require.NoError(t, mock.ExpectationsWereMet())
}
