package repository

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/enttest"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	_ "modernc.org/sqlite"
)

func newAdminDuplicateOperationRepoSQLite(t *testing.T) (*adminDuplicateOperationRepository, *dbent.Client) {
	t.Helper()

	db, err := sql.Open("sqlite", fmt.Sprintf("file:admin_duplicate_operation_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano()))
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec("PRAGMA foreign_keys = ON")
	require.NoError(t, err)

	drv := entsql.OpenDB(dialect.SQLite, db)
	client := enttest.NewClient(t, enttest.WithOptions(dbent.Driver(drv)))
	t.Cleanup(func() { _ = client.Close() })
	return &adminDuplicateOperationRepository{client: client}, client
}

func TestAdminDuplicateOperationRepositoryRoundTripWithStringID(t *testing.T) {
	repo, client := newAdminDuplicateOperationRepoSQLite(t)
	ctx := context.Background()
	createdAt := time.Date(2026, 12, 10, 12, 30, 0, 0, time.UTC)
	want := &service.AdminDuplicateOperation{
		OperationID:  "operation-64-character-compatible-id",
		ResourceKind: service.AdminDuplicateOperationResourceAccount,
		Fingerprint:  "fingerprint-1",
		TargetID:     42,
		CreatedAt:    createdAt,
	}

	require.NoError(t, repo.Create(ctx, want))
	require.Equal(t, "operation-64-character-compatible-id", want.OperationID)
	got, err := repo.GetByOperationID(ctx, want.OperationID)
	require.NoError(t, err)
	require.Equal(t, want.OperationID, got.OperationID)
	require.Equal(t, want.ResourceKind, got.ResourceKind)
	require.Equal(t, want.Fingerprint, got.Fingerprint)
	require.Equal(t, want.TargetID, got.TargetID)
	require.WithinDuration(t, createdAt, got.CreatedAt, time.Second)

	tx, err := client.Tx(ctx)
	require.NoError(t, err)
	txCtx := dbent.NewTxContext(ctx, tx)
	inside, err := repo.GetByOperationID(txCtx, want.OperationID)
	require.NoError(t, err)
	require.Equal(t, want.OperationID, inside.OperationID)

	rolledBack := &service.AdminDuplicateOperation{
		OperationID:  "operation-to-rollback",
		ResourceKind: service.AdminDuplicateOperationResourceChannelMonitor,
		Fingerprint:  "fingerprint-rollback",
		TargetID:     99,
	}
	require.NoError(t, repo.Create(txCtx, rolledBack))
	require.NoError(t, tx.Rollback())
	rolledBackRecord, err := repo.GetByOperationID(ctx, rolledBack.OperationID)
	require.NoError(t, err)
	require.Nil(t, rolledBackRecord)

	missing, err := repo.GetByOperationID(ctx, "missing-operation")
	require.NoError(t, err)
	require.Nil(t, missing)
}
