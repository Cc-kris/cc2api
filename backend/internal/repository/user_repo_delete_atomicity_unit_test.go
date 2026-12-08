//go:build unit

package repository

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/enttest"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

func newDeleteAtomicitySQLiteRepos(t *testing.T) (*userRepository, *apiKeyRepository, *dbent.Client, *sql.DB) {
	t.Helper()

	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared", strings.ReplaceAll(t.Name(), "/", "_"))
	db, err := sql.Open("sqlite", dsn)
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })

	_, err = db.Exec("PRAGMA foreign_keys = ON")
	require.NoError(t, err)

	drv := entsql.OpenDB(dialect.SQLite, db)
	client := enttest.NewClient(t, enttest.WithOptions(dbent.Driver(drv)))
	t.Cleanup(func() { _ = client.Close() })

	return &userRepository{client: client, sql: db}, &apiKeyRepository{client: client, sql: db}, client, db
}

func TestUserRepository_Delete_OuterTxAtomicityAndTombstone(t *testing.T) {
	userRepo, apiKeyRepo, client, db := newDeleteAtomicitySQLiteRepos(t)
	ctx := context.Background()

	user := mustCreateAPIKeyRepoUser(t, ctx, client, "atomic-delete@test.com")
	key1 := &service.APIKey{UserID: user.ID, Key: "sk-unit-atomic-1", Name: "k1", Status: service.StatusActive}
	key2 := &service.APIKey{UserID: user.ID, Key: "sk-unit-atomic-2", Name: "k2", Status: service.StatusActive}
	require.NoError(t, apiKeyRepo.Create(ctx, key1))
	require.NoError(t, apiKeyRepo.Create(ctx, key2))

	listParams := pagination.PaginationParams{Page: 1, PageSize: 10}

	// Case 1: 外层事务回滚时，API Key tombstone 软删与用户软删必须一起回滚，不得提前提交。
	tx, err := client.Tx(ctx)
	require.NoError(t, err)
	opCtx := dbent.NewTxContext(ctx, tx)

	require.NoError(t, apiKeyRepo.Delete(opCtx, key1.ID))
	require.NoError(t, apiKeyRepo.Delete(opCtx, key2.ID))
	require.NoError(t, userRepo.Delete(opCtx, user.ID))
	require.NoError(t, tx.Rollback())

	gotUser, err := userRepo.GetByID(ctx, user.ID)
	require.NoError(t, err, "outer tx rollback must preserve user")
	require.Equal(t, user.ID, gotUser.ID)

	keysAfterRollback, _, err := apiKeyRepo.ListByUserID(ctx, user.ID, listParams, service.APIKeyListFilters{})
	require.NoError(t, err)
	require.Len(t, keysAfterRollback, 2, "outer tx rollback must preserve both API keys")

	// Case 2: 外层事务提交时，API Key 被 tombstone 覆盖软删且用户被软删，不留存明文 Key。
	tx2, err := client.Tx(ctx)
	require.NoError(t, err)
	opCtx2 := dbent.NewTxContext(ctx, tx2)

	require.NoError(t, apiKeyRepo.Delete(opCtx2, key1.ID))
	require.NoError(t, apiKeyRepo.Delete(opCtx2, key2.ID))
	require.NoError(t, userRepo.Delete(opCtx2, user.ID))
	require.NoError(t, tx2.Commit())

	_, err = userRepo.GetByID(ctx, user.ID)
	require.ErrorIs(t, err, service.ErrUserNotFound)

	keysAfterCommit, _, err := apiKeyRepo.ListByUserID(ctx, user.ID, listParams, service.APIKeyListFilters{})
	require.NoError(t, err)
	require.Empty(t, keysAfterCommit)

	for _, tc := range []struct {
		id     int64
		rawKey string
	}{
		{id: key1.ID, rawKey: "sk-unit-atomic-1"},
		{id: key2.ID, rawKey: "sk-unit-atomic-2"},
	} {
		var storedKey string
		var deletedAt sql.NullTime
		require.NoError(t, db.QueryRowContext(ctx, `SELECT key, deleted_at FROM api_keys WHERE id = ?`, tc.id).Scan(&storedKey, &deletedAt))
		require.True(t, deletedAt.Valid, "api key must be soft-deleted")
		require.True(t, strings.HasPrefix(storedKey, fmt.Sprintf("__deleted__%d__", tc.id)), "api key must be tombstoned")
		require.NotEqual(t, tc.rawKey, storedKey, "plaintext key must not remain in api_keys")
	}

	// Case 3: 重复删除已 tombstone 的 Key 幂等返回 nil；不存在的 Key 返回 ErrAPIKeyNotFound。
	require.NoError(t, apiKeyRepo.Delete(ctx, key1.ID))
	require.ErrorIs(t, apiKeyRepo.Delete(ctx, 999999), service.ErrAPIKeyNotFound)
}

func TestUserRepository_Delete_StandaloneCommit(t *testing.T) {
	userRepo, _, client, _ := newDeleteAtomicitySQLiteRepos(t)
	ctx := context.Background()

	user := mustCreateAPIKeyRepoUser(t, ctx, client, "standalone-delete@test.com")
	require.NoError(t, userRepo.Delete(ctx, user.ID))

	_, err := userRepo.GetByID(ctx, user.ID)
	require.ErrorIs(t, err, service.ErrUserNotFound)

	require.ErrorIs(t, userRepo.Delete(ctx, user.ID), service.ErrUserNotFound)
}
