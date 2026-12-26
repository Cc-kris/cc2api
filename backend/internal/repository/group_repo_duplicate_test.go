//go:build unit

package repository

import (
	"context"
	"errors"
	"regexp"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	_ "github.com/Wei-Shaw/sub2api/ent/runtime"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func expectDuplicateTx(t *testing.T, sourceID, newID int64) (*groupRepository, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	// The transaction holds the only connection: a non-transactional write
	// would have to wait until the test context expires.
	db.SetMaxOpenConns(1)
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })
	mock.ExpectBegin()
	mock.ExpectQuery(`^INSERT INTO "groups" .* RETURNING "id"$`).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(newID))
	mock.ExpectExec(`^INSERT INTO account_groups .* SELECT ag.account_id, \$2, ag.priority, NOW\(\) .* WHERE ag.group_id = \$1 `).
		WithArgs(sourceID, newID, true, service.AccountTypeAPIKey).
		WillReturnResult(sqlmock.NewResult(0, 5))
	return newGroupRepositoryWithSQL(client, db), mock
}

const duplicateRouteSQL = `INSERT INTO composite_model_routes
	(group_id, public_model, match_type, target_platform, upstream_model, endpoint, priority, enabled, notes, created_at, updated_at)
	SELECT $2, public_model, match_type, target_platform, upstream_model, endpoint, priority, enabled, notes, NOW(), NOW()
	FROM composite_model_routes WHERE group_id = $1 AND deleted_at IS NULL
	ON CONFLICT (group_id, endpoint, match_type, public_model) WHERE deleted_at IS NULL DO NOTHING`

func TestCreateFromSourceCopiesLiveCompositeRoutesInTx(t *testing.T) {
	const sourceID, newID int64 = 7, 101
	for _, platform := range []string{service.PlatformComposite, service.PlatformOpenAI} {
		t.Run(platform, func(t *testing.T) {
			repo, mock := expectDuplicateTx(t, sourceID, newID)
			if platform == service.PlatformComposite {
				mock.ExpectExec("^"+regexp.QuoteMeta(duplicateRouteSQL)+"$").
					WithArgs(sourceID, newID).WillReturnResult(sqlmock.NewResult(0, 2))
			}
			mock.ExpectExec(`^INSERT INTO scheduler_outbox `).
				WithArgs(service.SchedulerOutboxEventGroupChanged, nil, newID, nil, sqlmock.AnyArg()).
				WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectCommit()

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			dup := &service.Group{Name: "Source (Copy)", Platform: platform, Status: "inactive", RequireOAuthOnly: true}
			require.NoError(t, repo.CreateFromSource(ctx, dup, sourceID))
			require.Equal(t, newID, dup.ID)
			require.EqualValues(t, 5, dup.AccountCount)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestCreateFromSourceRollsBackOnCompositeRouteCopyFailure(t *testing.T) {
	const sourceID, newID int64 = 7, 101
	repo, mock := expectDuplicateTx(t, sourceID, newID)
	failure := errors.New("route insert failed")
	mock.ExpectExec("^"+regexp.QuoteMeta(duplicateRouteSQL)+"$").
		WithArgs(sourceID, newID).WillReturnError(failure)
	mock.ExpectRollback()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	dup := &service.Group{Name: "Source (Copy)", Platform: service.PlatformComposite, Status: "inactive", RequireOAuthOnly: true}
	require.ErrorIs(t, repo.CreateFromSource(ctx, dup, sourceID), failure)
	require.NoError(t, mock.ExpectationsWereMet())
}
