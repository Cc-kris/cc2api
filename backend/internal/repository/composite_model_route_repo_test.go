//go:build unit

package repository

import (
	"context"
	"database/sql"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestCompositeRouteRepositoryCRUDAndIsolation(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	repo := NewCompositeModelRouteRepository(db)
	ctx := context.Background()
	route := service.CompositeModelRoute{GroupID: 10, PublicModel: "alias", MatchType: "exact", TargetPlatform: "openai", Endpoint: "responses", Priority: 100, Enabled: true}
	mock.ExpectQuery("WITH live_group AS.*FOR SHARE.*INSERT INTO composite_model_routes").WithArgs(int64(10), "alias", "exact", "openai", "", "responses", 100, true, "").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(7))
	require.NoError(t, repo.Create(ctx, &route))
	require.Equal(t, int64(7), route.ID)
	mock.ExpectQuery(`SELECT id FROM groups WHERE id = \$1 AND deleted_at IS NULL`).WithArgs(int64(10)).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(10))
	mock.ExpectQuery("SELECT .*JOIN groups.*g.deleted_at IS NULL.*g.platform = 'composite'.*ORDER BY r.priority, r.id").WithArgs(int64(10), false).WillReturnRows(sqlmock.NewRows([]string{"id", "group_id", "public_model", "match_type", "target_platform", "upstream_model", "endpoint", "priority", "enabled", "notes"}).AddRow(7, 10, "alias", "exact", "openai", "", "responses", 100, true, ""))
	routes, err := repo.ListByGroup(ctx, 10, false)
	require.NoError(t, err)
	require.Equal(t, []service.CompositeModelRoute{route}, routes)
	mock.ExpectExec("WITH live_group AS.*FOR SHARE.*UPDATE composite_model_routes.*group_id IN .*AND id=\\$2 AND deleted_at IS NULL").WithArgs(int64(10), int64(7), "alias", "exact", "openai", "", "responses", 100, true, "").WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, repo.Update(ctx, &route))
	mock.ExpectExec("WITH live_group AS.*FOR SHARE.*SET deleted_at=NOW.*group_id IN .*AND id=\\$2 AND deleted_at IS NULL").WithArgs(int64(11), int64(7)).WillReturnResult(sqlmock.NewResult(0, 0))
	require.ErrorIs(t, repo.Delete(ctx, 11, 7), service.ErrCompositeRouteNotFound)
	mock.ExpectExec("WITH live_group AS.*SET deleted_at=NOW").WithArgs(int64(10), int64(7)).WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, repo.Delete(ctx, 10, 7))
	mock.ExpectQuery("WITH live_group AS.*INSERT INTO").WillReturnError(sql.ErrNoRows)
	require.ErrorIs(t, repo.Create(ctx, &route), service.ErrGroupNotFound)
	mock.ExpectQuery("WITH live_group AS.*INSERT INTO").WillReturnError(&pq.Error{Code: "23505"})
	require.ErrorIs(t, repo.Create(ctx, &route), service.ErrCompositeRouteExists)
	require.NoError(t, mock.ExpectationsWereMet())
	mock.ExpectClose()
}

func TestCompositeRouteRepositoryListByGroupRequiresLiveGroup(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { require.NoError(t, db.Close()) }()
	repo := NewCompositeModelRouteRepository(db)

	for _, tc := range []struct {
		name string
		rows *sqlmock.Rows
	}{
		{name: "missing", rows: sqlmock.NewRows([]string{"id"})},
		{name: "soft deleted", rows: sqlmock.NewRows([]string{"id"})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mock.ExpectQuery(`SELECT id FROM groups WHERE id = \$1 AND deleted_at IS NULL`).WithArgs(int64(10)).WillReturnRows(tc.rows)
			_, err := repo.ListByGroup(context.Background(), 10, false)
			require.ErrorIs(t, err, service.ErrGroupNotFound)
		})
	}

	mock.ExpectQuery(`SELECT id FROM groups WHERE id = \$1 AND deleted_at IS NULL`).WithArgs(int64(11)).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(11))
	mock.ExpectQuery("SELECT .*JOIN groups.*g.deleted_at IS NULL.*g.platform = 'composite'.*ORDER BY r.priority, r.id").WithArgs(int64(11), false).WillReturnRows(sqlmock.NewRows([]string{"id", "group_id", "public_model", "match_type", "target_platform", "upstream_model", "endpoint", "priority", "enabled", "notes"}))
	routes, err := repo.ListByGroup(context.Background(), 11, false)
	require.NoError(t, err)
	require.Empty(t, routes)

	mock.ExpectQuery(`SELECT id FROM groups WHERE id = \$1 AND deleted_at IS NULL`).WithArgs(int64(12)).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(12))
	mock.ExpectQuery("SELECT .*JOIN groups.*g.deleted_at IS NULL.*g.platform = 'composite'.*ORDER BY r.priority, r.id").WithArgs(int64(12), false).WillReturnRows(sqlmock.NewRows([]string{"id", "group_id", "public_model", "match_type", "target_platform", "upstream_model", "endpoint", "priority", "enabled", "notes"}))
	routes, err = repo.ListByGroup(context.Background(), 12, false)
	require.NoError(t, err)
	require.Empty(t, routes, "existing non-composite group has no composite routes")
	require.NoError(t, mock.ExpectationsWereMet())
	mock.ExpectClose()
}
