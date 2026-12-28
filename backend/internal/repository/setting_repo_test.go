package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/enttest"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

func TestSettingRepository_RunSettingsUpdateTx_PostgresAdvisoryLockAndCommit(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	entClient := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	repo := NewSettingRepository(entClient)
	txWriter, ok := repo.(service.TransactionalSettingWriter)
	require.True(t, ok, "settingRepository must implement service.TransactionalSettingWriter")

	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta(`SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`)).
		WithArgs("payment_config_quick_custom").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT .* FROM "settings" WHERE "settings"\."key" IN \(\$1, \$2\)`).
		WithArgs(service.SettingQuickAmounts, service.SettingCustomAmountEnabled).
		WillReturnRows(sqlmock.NewRows([]string{"id", "key", "value", "updated_at"}))
	mock.ExpectQuery(`INSERT INTO "settings"`).
		WithArgs(
			service.SettingCustomAmountEnabled, sqlmock.AnyArg(), "false",
			service.SettingQuickAmounts, sqlmock.AnyArg(), "[10,50]",
		).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1).AddRow(2))
	mock.ExpectCommit()

	err = txWriter.RunSettingsUpdateTx(
		context.Background(),
		"payment_config_quick_custom",
		[]string{service.SettingQuickAmounts, service.SettingCustomAmountEnabled},
		func(stored map[string]string) (map[string]string, error) {
			require.Empty(t, stored)
			return map[string]string{
				service.SettingQuickAmounts:        "[10,50]",
				service.SettingCustomAmountEnabled: "false",
			}, nil
		},
	)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSettingRepository_RunSettingsUpdateTx_PostgresRollbackOnError(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	entClient := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	repo := NewSettingRepository(entClient)
	txWriter := repo.(service.TransactionalSettingWriter)

	validationErr := errors.New("validation failed")
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta(`SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`)).
		WithArgs("payment_config_quick_custom").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT .* FROM "settings" WHERE "settings"\."key" IN \(\$1, \$2\)`).
		WithArgs(service.SettingQuickAmounts, service.SettingCustomAmountEnabled).
		WillReturnRows(sqlmock.NewRows([]string{"id", "key", "value", "updated_at"}))
	mock.ExpectRollback()

	err = txWriter.RunSettingsUpdateTx(
		context.Background(),
		"payment_config_quick_custom",
		[]string{service.SettingQuickAmounts, service.SettingCustomAmountEnabled},
		func(map[string]string) (map[string]string, error) {
			return nil, validationErr
		},
	)
	require.ErrorIs(t, err, validationErr)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSettingRepository_ConcurrentPaymentConfigQuickAmountsUpdate(t *testing.T) {
	ctx := context.Background()
	dbName := fmt.Sprintf(
		"file:%s?mode=memory&cache=shared",
		strings.NewReplacer("/", "_", " ", "_").Replace(t.Name()),
	)
	db, err := sql.Open("sqlite", dbName)
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec("PRAGMA foreign_keys = ON")
	require.NoError(t, err)

	drv := entsql.OpenDB(dialect.SQLite, db)
	client := enttest.NewClient(t, enttest.WithOptions(dbent.Driver(drv)))
	t.Cleanup(func() { _ = client.Close() })

	repo := NewSettingRepository(client)
	svc := service.NewPaymentConfigService(client, repo, nil)

	for round := 0; round < 10; round++ {
		initAmounts := []float64{10, 50}
		initCustom := true
		require.NoError(t, svc.UpdatePaymentConfig(ctx, service.UpdatePaymentConfigRequest{
			QuickAmounts:        &initAmounts,
			CustomAmountEnabled: &initCustom,
		}))

		start := make(chan struct{})
		var wg sync.WaitGroup
		var errA, errB error

		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			empty := []float64{}
			errA = svc.UpdatePaymentConfig(ctx, service.UpdatePaymentConfigRequest{
				QuickAmounts: &empty,
			})
		}()
		go func() {
			defer wg.Done()
			<-start
			disable := false
			errB = svc.UpdatePaymentConfig(ctx, service.UpdatePaymentConfigRequest{
				CustomAmountEnabled: &disable,
			})
		}()
		close(start)
		wg.Wait()

		require.True(t, (errA == nil) != (errB == nil), "round %d: errA=%v errB=%v", round, errA, errB)
		if errA != nil {
			require.Equal(t, "INVALID_QUICK_AMOUNTS", infraerrors.Reason(errA))
		}
		if errB != nil {
			require.Equal(t, "INVALID_QUICK_AMOUNTS", infraerrors.Reason(errB))
		}

		cfg, err := svc.GetPaymentConfig(ctx)
		require.NoError(t, err)
		require.False(t, len(cfg.QuickAmounts) == 0 && !cfg.CustomAmountEnabled,
			"round %d: persisted illegal empty+disabled state", round)
	}
}
