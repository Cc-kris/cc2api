package repository

import (
	"context"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestAPIKeyRepository_GetByKeyForAuth_SelectsModelAllowlist_SQLite(t *testing.T) {
	repo, client := newAPIKeyRepoSQLite(t)
	ctx := context.Background()
	user := mustCreateAPIKeyRepoUser(t, ctx, client, "getbykey-auth-allowlist@example.test")
	for _, tc := range []struct {
		name      string
		allowlist map[string][]string
	}{
		{name: "restricted", allowlist: map[string][]string{"patterns": {"alpha"}}},
		{name: "unrestricted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			builder := client.Group.Create().SetName(tc.name).SetPlatform(service.PlatformComposite)
			if tc.allowlist != nil {
				builder.SetModelAllowlist(tc.allowlist)
			}
			group := builder.SaveX(ctx)
			key := &service.APIKey{Key: "test-auth-allowlist-" + tc.name, UserID: user.ID, GroupID: &group.ID, Name: tc.name, Status: service.StatusActive}
			require.NoError(t, repo.Create(ctx, key))

			got, err := repo.GetByKeyForAuth(ctx, key.Key)
			require.NoError(t, err)
			require.NotNil(t, got.Group)
			if tc.allowlist == nil {
				require.Empty(t, got.Group.ModelAllowlist)
			} else {
				require.Equal(t, tc.allowlist, got.Group.ModelAllowlist)
			}
		})
	}
}

func TestAPIKeyRepository_UpdateGroupBinding_SQLite(t *testing.T) {
	repo, client := newAPIKeyRepoSQLite(t)
	ctx := context.Background()
	user := mustCreateAPIKeyRepoUser(t, ctx, client, "update-group-binding@example.test")
	oldGroup := client.Group.Create().SetName("old").SaveX(ctx)
	liveGroup := client.Group.Create().SetName("live").SaveX(ctx)
	deletedGroup := client.Group.Create().SetName("deleted").SetDeletedAt(time.Now()).SaveX(ctx)
	key := &service.APIKey{Key: "test-update-group-binding", UserID: user.ID, GroupID: &oldGroup.ID, Name: "original", Status: service.StatusActive}
	require.NoError(t, repo.Create(ctx, key))

	key.GroupID = &liveGroup.ID
	require.NoError(t, repo.Update(ctx, key, service.APIKeyUpdateFields{GroupID: true}))
	got, err := repo.GetByID(ctx, key.ID)
	require.NoError(t, err)
	require.Equal(t, &liveGroup.ID, got.GroupID)

	for _, tc := range []struct {
		name string
		id   int64
		werr error
	}{
		{name: "missing group", id: deletedGroup.ID + 1, werr: service.ErrGroupNotFound},
		{name: "soft-deleted group", id: deletedGroup.ID, werr: service.ErrAPIKeyNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key.GroupID, key.Name = &tc.id, "must not be saved"
			require.ErrorIs(t, repo.Update(ctx, key, service.APIKeyUpdateFields{GroupID: true, Name: true}), tc.werr)
			got, err := repo.GetByID(ctx, key.ID)
			require.NoError(t, err)
			require.Equal(t, &liveGroup.ID, got.GroupID)
			require.Equal(t, "original", got.Name)
		})
	}

	// Existing attachments to a soft-deleted group remain editable, unlike new bindings.
	client.Group.UpdateOneID(liveGroup.ID).SetDeletedAt(time.Now()).SaveX(ctx)
	key.GroupID, key.Name = &liveGroup.ID, "renamed"
	require.NoError(t, repo.Update(ctx, key, service.APIKeyUpdateFields{GroupID: true, Name: true}))
	stored := client.APIKey.GetX(ctx, key.ID)
	require.Equal(t, &liveGroup.ID, stored.GroupID)
	require.Equal(t, "renamed", stored.Name)
}

func TestAPIKeyRepository_UpdateGroupBinding_PostgresKeepsShareLock(t *testing.T) {
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherEqual))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	repo := newAPIKeyRepositoryWithSQL(client, db)
	groupID := int64(42)
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT deleted_at IS NULL FROM groups WHERE id = $1 FOR SHARE").WithArgs(groupID).
		WillReturnRows(sqlmock.NewRows([]string{"live"}))
	mock.ExpectRollback()
	require.ErrorIs(t, repo.Update(context.Background(), &service.APIKey{GroupID: &groupID}, service.APIKeyUpdateFields{GroupID: true}), service.ErrGroupNotFound)
	require.NoError(t, mock.ExpectationsWereMet())
}
