//go:build unit

package service_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/enttest"
	"github.com/Wei-Shaw/sub2api/ent/redeemcode"
	dbuser "github.com/Wei-Shaw/sub2api/ent/user"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

type quotaTxIsolationSpyRepo struct {
	err     error
	calls   int
	lastCtx context.Context
}

func (r *quotaTxIsolationSpyRepo) GetByUserPlatform(context.Context, int64, string) (*service.UserPlatformQuotaRecord, error) {
	return nil, nil
}

func (r *quotaTxIsolationSpyRepo) BulkInsertInitial(ctx context.Context, _ []service.UserPlatformQuotaRecord) error {
	r.calls++
	r.lastCtx = ctx
	return r.err
}

func (r *quotaTxIsolationSpyRepo) IncrementUsageWithReset(context.Context, int64, string, float64, time.Time) error {
	return nil
}

func (r *quotaTxIsolationSpyRepo) ListByUser(context.Context, int64) ([]service.UserPlatformQuotaRecord, error) {
	return nil, nil
}

func (r *quotaTxIsolationSpyRepo) UpsertForUser(context.Context, int64, []service.UserPlatformQuotaRecord) error {
	return nil
}

func (r *quotaTxIsolationSpyRepo) ResetExpiredWindow(context.Context, int64, string, string, time.Time) error {
	return nil
}

func newQuotaTxIsolationTestEnv(
	t *testing.T,
	settings map[string]string,
	quotaRepo service.UserPlatformQuotaRepository,
) (*service.AuthService, *dbent.Client) {
	t.Helper()

	dbName := fmt.Sprintf("file:auth_quota_tx_iso_%d?mode=memory&cache=shared", time.Now().UnixNano())
	db, err := sql.Open("sqlite", dbName)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	_, err = db.Exec("PRAGMA foreign_keys = ON")
	require.NoError(t, err)

	drv := entsql.OpenDB(dialect.SQLite, db)
	client := enttest.NewClient(t, enttest.WithOptions(dbent.Driver(drv)))
	t.Cleanup(func() { _ = client.Close() })

	cfg := &config.Config{
		JWT: config.JWTConfig{
			Secret:                   "test-quota-tx-isolation-secret",
			ExpireHour:               1,
			AccessTokenExpireMinutes: 60,
			RefreshTokenExpireDays:   7,
		},
	}
	settingSvc := service.NewSettingService(&emailBindSettingRepoStub{values: settings}, cfg)
	userRepo := repository.NewUserRepository(client, db)
	redeemRepo := repository.NewRedeemCodeRepository(client)
	refreshCache := newEmailBindRefreshTokenCacheStub()

	svc := service.NewAuthService(
		client,
		userRepo,
		redeemRepo,
		refreshCache,
		cfg,
		settingSvc,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		quotaRepo,
	)
	return svc, client
}

func TestRegister_QuotaSnapshotFailureDetachesOuterTxAndPreservesUser(t *testing.T) {
	ctx := context.Background()
	quotaSpy := &quotaTxIsolationSpyRepo{err: errors.New("injected quota db error")}
	svc, client := newQuotaTxIsolationTestEnv(t, map[string]string{
		service.SettingKeyRegistrationEnabled:   "true",
		service.SettingKeyDefaultPlatformQuotas: `{"anthropic":{"daily":5}}`,
	}, quotaSpy)

	tx, err := client.Tx(ctx)
	require.NoError(t, err)
	txCtx := dbent.NewTxContext(ctx, tx)

	token, u, err := svc.Register(txCtx, "email-iso@example.com", "password123")
	require.NoError(t, err)
	require.NotEmpty(t, token)
	require.NotNil(t, u)
	require.NoError(t, tx.Commit())

	require.Equal(t, 1, quotaSpy.calls)
	require.Nil(t, dbent.TxFromContext(quotaSpy.lastCtx), "snapshotPlatformQuotaDefaults must detach caller tx")

	stored, err := client.User.Query().Where(dbuser.EmailEQ("email-iso@example.com")).Only(ctx)
	require.NoError(t, err)
	require.Equal(t, u.ID, stored.ID)
}

func TestRegisterWithInvitation_QuotaSnapshotIsolatedAndMainFailureAtomic(t *testing.T) {
	ctx := context.Background()

	t.Run("snapshot failure does not roll back user or invitation code", func(t *testing.T) {
		quotaSpy := &quotaTxIsolationSpyRepo{err: errors.New("injected invite quota db error")}
		svc, client := newQuotaTxIsolationTestEnv(t, map[string]string{
			service.SettingKeyRegistrationEnabled:   "true",
			service.SettingKeyInvitationCodeEnabled: "true",
			service.SettingKeyDefaultPlatformQuotas: `{"grok":{"daily":3}}`,
		}, quotaSpy)

		_, err := client.RedeemCode.Create().
			SetCode("INV-ISO-001").
			SetType(service.RedeemTypeInvitation).
			SetStatus(service.StatusUnused).
			SetValue(0).
			Save(ctx)
		require.NoError(t, err)

		tx, err := client.Tx(ctx)
		require.NoError(t, err)
		txCtx := dbent.NewTxContext(ctx, tx)

		token, u, err := svc.RegisterWithVerification(txCtx, "invite-iso@example.com", "password123", "", "", "INV-ISO-001", "")
		require.NoError(t, err)
		require.NotEmpty(t, token)
		require.NotNil(t, u)
		require.NoError(t, tx.Commit())

		require.Equal(t, 1, quotaSpy.calls)
		require.Nil(t, dbent.TxFromContext(quotaSpy.lastCtx))

		storedUser, err := client.User.Query().Where(dbuser.EmailEQ("invite-iso@example.com")).Only(ctx)
		require.NoError(t, err)
		require.Equal(t, u.ID, storedUser.ID)

		rc, err := client.RedeemCode.Query().Where(redeemcode.CodeEQ("INV-ISO-001")).Only(ctx)
		require.NoError(t, err)
		require.Equal(t, service.StatusUsed, rc.Status)
		require.NotNil(t, rc.UsedBy)
		require.Equal(t, u.ID, *rc.UsedBy)
	})

	t.Run("outer tx rollback reverts user and invitation code atomically", func(t *testing.T) {
		quotaSpy := &quotaTxIsolationSpyRepo{}
		svc, client := newQuotaTxIsolationTestEnv(t, map[string]string{
			service.SettingKeyRegistrationEnabled:   "true",
			service.SettingKeyInvitationCodeEnabled: "true",
			service.SettingKeyDefaultPlatformQuotas: `{"anthropic":{"daily":5}}`,
		}, quotaSpy)

		_, err := client.RedeemCode.Create().
			SetCode("INV-RB-001").
			SetType(service.RedeemTypeInvitation).
			SetStatus(service.StatusUnused).
			SetValue(0).
			Save(ctx)
		require.NoError(t, err)

		tx, err := client.Tx(ctx)
		require.NoError(t, err)
		txCtx := dbent.NewTxContext(ctx, tx)

		_, _, err = svc.RegisterWithVerification(txCtx, "invite-rb@example.com", "password123", "", "", "INV-RB-001", "")
		require.NoError(t, err)
		// Simulate downstream main-transaction failure forcing rollback.
		require.NoError(t, tx.Rollback())

		count, err := client.User.Query().Where(dbuser.EmailEQ("invite-rb@example.com")).Count(ctx)
		require.NoError(t, err)
		require.Zero(t, count)

		rc, err := client.RedeemCode.Query().Where(redeemcode.CodeEQ("INV-RB-001")).Only(ctx)
		require.NoError(t, err)
		require.Equal(t, service.StatusUnused, rc.Status)
	})
}

func TestOAuthSignup_EmailAndDingTalkQuotaSnapshotIsolatedAndMainTxAtomic(t *testing.T) {
	ctx := context.Background()

	for _, tc := range []struct {
		name         string
		signupSource string
		email        string
	}{
		{name: "email_oauth", signupSource: "email", email: "oauth-email-iso@example.com"},
		{name: "dingtalk_oauth", signupSource: "dingtalk", email: "oauth-dingtalk-iso@example.com"},
	} {
		t.Run(tc.name+"_snapshot_failure_isolated", func(t *testing.T) {
			quotaSpy := &quotaTxIsolationSpyRepo{err: errors.New("injected oauth quota db error")}
			svc, client := newQuotaTxIsolationTestEnv(t, map[string]string{
				service.SettingKeyRegistrationEnabled:   "true",
				service.SettingKeyDefaultPlatformQuotas: `{"grok":{"daily":2}}`,
			}, quotaSpy)

			tx, err := client.Tx(ctx)
			require.NoError(t, err)
			txCtx := dbent.NewTxContext(ctx, tx)

			tp, u, err := svc.LoginOrRegisterOAuthWithTokenPair(txCtx, tc.email, "oauth-user", "", "", tc.signupSource)
			require.NoError(t, err)
			require.NotNil(t, tp)
			require.NotEmpty(t, tp.AccessToken)
			require.NotNil(t, u)
			require.NoError(t, tx.Commit())

			require.Equal(t, 1, quotaSpy.calls)
			require.Nil(t, dbent.TxFromContext(quotaSpy.lastCtx))

			stored, err := client.User.Query().Where(dbuser.EmailEQ(tc.email)).Only(ctx)
			require.NoError(t, err)
			require.Equal(t, u.ID, stored.ID)
		})

		t.Run(tc.name+"_outer_tx_rollback_reverts_user", func(t *testing.T) {
			quotaSpy := &quotaTxIsolationSpyRepo{}
			svc, client := newQuotaTxIsolationTestEnv(t, map[string]string{
				service.SettingKeyRegistrationEnabled:   "true",
				service.SettingKeyDefaultPlatformQuotas: `{"grok":{"daily":2}}`,
			}, quotaSpy)

			tx, err := client.Tx(ctx)
			require.NoError(t, err)
			txCtx := dbent.NewTxContext(ctx, tx)

			_, _, err = svc.LoginOrRegisterOAuthWithTokenPair(txCtx, "rb-"+tc.email, "oauth-rb", "", "", tc.signupSource)
			require.NoError(t, err)
			require.NoError(t, tx.Rollback())

			count, err := client.User.Query().Where(dbuser.EmailEQ("rb-" + tc.email)).Count(ctx)
			require.NoError(t, err)
			require.Zero(t, count)
		})
	}
}
