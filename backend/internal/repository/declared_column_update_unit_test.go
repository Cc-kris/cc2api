package repository

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestUserRepositoryUpdate_DeclaredColumnsPreserveConcurrentMutations_SQLite(t *testing.T) {
	repo, client := newUserEntRepo(t)
	ctx := context.Background()

	user := &service.User{
		Email:        "declared-user@example.com",
		Username:     "before",
		PasswordHash: "hash",
		Role:         service.RoleUser,
		Status:       service.StatusActive,
		Balance:      10.0,
		Concurrency:  3,
		RPMLimit:     30,
	}
	require.NoError(t, repo.Create(ctx, user))
	grp := client.Group.Create().SetName("granted-group").SaveX(ctx)

	// Stale snapshot taken before concurrent mutations.
	stale, err := repo.GetByID(ctx, user.ID)
	require.NoError(t, err)
	require.InDelta(t, 10.0, stale.Balance, 1e-9)

	// Simulate concurrent atomic mutations: recharge, deduction, status ban, concurrency, rpm, restrict flag, allowed group grant.
	require.NoError(t, repo.UpdateBalance(ctx, user.ID, 5.0)) // balance=15, total_recharged=5
	require.NoError(t, repo.DeductBalance(ctx, user.ID, 3.5)) // balance=11.5
	require.NoError(t, repo.UpdateConcurrency(ctx, user.ID, 4))
	_, err = client.User.UpdateOneID(user.ID).
		SetStatus(service.StatusDisabled).
		SetRpmLimit(120).
		SetRestrictPublicGroups(true).
		Save(ctx)
	require.NoError(t, err)
	require.NoError(t, repo.AddGroupToAllowedGroups(ctx, user.ID, grp.ID))

	// Profile update with stale snapshot declaring only Username must NOT overwrite any undeclared column.
	stale.Username = "after"
	stale.Balance = 999.0
	stale.TotalRecharged = 999.0
	stale.Status = service.StatusActive
	stale.Concurrency = 1
	stale.RPMLimit = 1
	stale.RestrictPublicGroups = false
	stale.AllowedGroups = nil
	require.NoError(t, repo.Update(ctx, stale, service.UserUpdateFields{Username: true}))

	got, err := repo.GetByID(ctx, user.ID)
	require.NoError(t, err)
	require.Equal(t, "after", got.Username)
	require.InDelta(t, 11.5, got.Balance, 1e-9, "balance must never be overwritten by Update")
	require.InDelta(t, 5.0, got.TotalRecharged, 1e-9, "total_recharged must never be overwritten by Update")
	require.Equal(t, service.StatusDisabled, got.Status, "concurrent ban must survive stale profile edit")
	require.Equal(t, 7, got.Concurrency, "concurrent concurrency adjustment must survive")
	require.Equal(t, 120, got.RPMLimit, "concurrent rpm limit must survive")
	require.True(t, got.RestrictPublicGroups, "concurrent restrict_public_groups flag must survive")
	require.Equal(t, []int64{grp.ID}, got.AllowedGroups, "concurrent allowed_groups grant must survive")

	// Empty field mask is a no-op.
	got.Username = "should-not-write"
	require.NoError(t, repo.Update(ctx, got, service.UserUpdateFields{}))
	afterNoop, err := repo.GetByID(ctx, user.ID)
	require.NoError(t, err)
	require.Equal(t, "after", afterNoop.Username)

	// Explicit RestrictPublicGroups declaration updates only that flag.
	afterNoop.RestrictPublicGroups = false
	require.NoError(t, repo.Update(ctx, afterNoop, service.UserUpdateFields{RestrictPublicGroups: true}))
	afterRestrict, err := repo.GetByID(ctx, user.ID)
	require.NoError(t, err)
	require.False(t, afterRestrict.RestrictPublicGroups)
}

func TestUserRepositoryUpdate_ConcurrentProfileAndBalanceDoNotClobber_SQLite(t *testing.T) {
	repo, _ := newUserEntRepo(t)
	ctx := context.Background()

	user := &service.User{
		Email:        "concurrent-user@example.com",
		Username:     "initial",
		PasswordHash: "hash",
		Role:         service.RoleUser,
		Status:       service.StatusActive,
		Balance:      100.0,
	}
	require.NoError(t, repo.Create(ctx, user))

	const iterations = 10
	var wg sync.WaitGroup
	errCh := make(chan error, iterations*2)

	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range iterations {
			snap, err := repo.GetByID(ctx, user.ID)
			if err != nil {
				errCh <- err
				return
			}
			snap.Username = fmt.Sprintf("user-v%d", i+1)
			if err := repo.Update(ctx, snap, service.UserUpdateFields{Username: true}); err != nil {
				errCh <- err
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for range iterations {
			if err := repo.DeductBalance(ctx, user.ID, 1.5); err != nil {
				errCh <- err
				return
			}
		}
	}()
	wg.Wait()
	close(errCh)
	for err := range errCh {
		require.NoError(t, err)
	}

	got, err := repo.GetByID(ctx, user.ID)
	require.NoError(t, err)
	require.Equal(t, fmt.Sprintf("user-v%d", iterations), got.Username)
	require.InDelta(t, 100.0-float64(iterations)*1.5, got.Balance, 1e-9)
}

func TestUserRepository_AdjustAndSetBalance_PostgresSQL(t *testing.T) {
	t.Run("AdjustBalance success", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
		repo := newUserRepositoryWithSQL(client, db)

		mock.ExpectQuery(`UPDATE users\s+SET balance = balance \+ \$1, updated_at = NOW\(\)\s+WHERE id = \$2 AND deleted_at IS NULL AND balance \+ \$1 >= 0\s+RETURNING balance - \$1, balance`).
			WithArgs(5.0, int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"old", "new"}).AddRow(10.0, 15.0))

		change, err := repo.AdjustBalance(context.Background(), 7, 5.0)
		require.NoError(t, err)
		require.Equal(t, service.BalanceChange{Old: 10.0, New: 15.0}, change)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("AdjustBalance negative returns ErrBalanceNegative with real balance", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
		repo := newUserRepositoryWithSQL(client, db)

		mock.ExpectQuery(`UPDATE users\s+SET balance = balance \+ \$1`).
			WithArgs(-4.0, int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"old", "new"}))
		mock.ExpectQuery(`SELECT balance FROM users WHERE id = \$1 AND deleted_at IS NULL`).
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"balance"}).AddRow(3.0))

		change, err := repo.AdjustBalance(context.Background(), 7, -4.0)
		require.ErrorIs(t, err, service.ErrBalanceNegative)
		require.Equal(t, service.BalanceChange{Old: 3.0, New: -1.0}, change)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("AdjustBalance missing user returns ErrUserNotFound", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
		repo := newUserRepositoryWithSQL(client, db)

		mock.ExpectQuery(`UPDATE users\s+SET balance = balance \+ \$1`).
			WithArgs(1.0, int64(999)).
			WillReturnRows(sqlmock.NewRows([]string{"old", "new"}))
		mock.ExpectQuery(`SELECT balance FROM users WHERE id = \$1 AND deleted_at IS NULL`).
			WithArgs(int64(999)).
			WillReturnRows(sqlmock.NewRows([]string{"balance"}))

		_, err = repo.AdjustBalance(context.Background(), 999, 1.0)
		require.ErrorIs(t, err, service.ErrUserNotFound)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("SetBalance success", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
		repo := newUserRepositoryWithSQL(client, db)

		mock.ExpectQuery(`UPDATE users AS u\s+SET balance = \$1, updated_at = NOW\(\)\s+FROM \(SELECT id, balance FROM users WHERE id = \$2 AND deleted_at IS NULL\) AS prev`).
			WithArgs(2.0, int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"old", "new"}).AddRow(7.0, 2.0))

		change, err := repo.SetBalance(context.Background(), 7, 2.0)
		require.NoError(t, err)
		require.Equal(t, service.BalanceChange{Old: 7.0, New: 2.0}, change)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("SetBalance negative rejected before update", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
		repo := newUserRepositoryWithSQL(client, db)

		mock.ExpectQuery(`SELECT balance FROM users WHERE id = \$1 AND deleted_at IS NULL`).
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"balance"}).AddRow(7.0))

		change, err := repo.SetBalance(context.Background(), 7, -1.0)
		require.ErrorIs(t, err, service.ErrBalanceNegative)
		require.Equal(t, service.BalanceChange{Old: 7.0, New: -1.0}, change)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestAPIKeyRepositoryUpdate_DeclaredColumnsPreserveConcurrentUsage_SQLite(t *testing.T) {
	repo, client := newAPIKeyRepoSQLite(t)
	ctx := context.Background()
	user := mustCreateAPIKeyRepoUser(t, ctx, client, "declared-apikey@example.com")

	key := &service.APIKey{
		UserID:      user.ID,
		Key:         "sk-declared-apikey",
		Name:        "before",
		Status:      service.StatusActive,
		Quota:       100,
		RateLimit5h: 50,
	}
	require.NoError(t, repo.Create(ctx, key))

	// Stale snapshot taken before billing hot path increments quota and rate-limit usage.
	stale, err := repo.GetByID(ctx, key.ID)
	require.NoError(t, err)
	require.Zero(t, stale.QuotaUsed)

	newUsed, err := repo.IncrementQuotaUsed(ctx, key.ID, 30)
	require.NoError(t, err)
	require.InDelta(t, 30, newUsed, 1e-9)

	win := time.Now().UTC().Truncate(time.Second)
	_, err = client.APIKey.UpdateOneID(key.ID).
		SetUsage5h(12.5).
		SetUsage1d(24.0).
		SetUsage7d(48.0).
		SetWindow5hStart(win).
		SetWindow1dStart(win).
		SetWindow7dStart(win).
		Save(ctx)
	require.NoError(t, err)

	// Stale metadata edit declaring only Name must NOT clobber quota_used or rate-limit counters.
	stale.Name = "after"
	stale.QuotaUsed = 0
	stale.Usage5h = 0
	stale.Usage1d = 0
	stale.Usage7d = 0
	stale.Window5hStart = nil
	require.NoError(t, repo.Update(ctx, stale, service.APIKeyUpdateFields{Name: true}))

	got, err := repo.GetByID(ctx, key.ID)
	require.NoError(t, err)
	require.Equal(t, "after", got.Name)
	require.InDelta(t, 30, got.QuotaUsed, 1e-9, "quota_used must not be reverted by name edit")
	require.InDelta(t, 12.5, got.Usage5h, 1e-9, "usage_5h must not be reverted")
	require.InDelta(t, 24.0, got.Usage1d, 1e-9, "usage_1d must not be reverted")
	require.InDelta(t, 48.0, got.Usage7d, 1e-9, "usage_7d must not be reverted")
	require.NotNil(t, got.Window5hStart)

	// Empty field mask is a no-op.
	got.Name = "noop-name"
	require.NoError(t, repo.Update(ctx, got, service.APIKeyUpdateFields{}))
	afterNoop, err := repo.GetByID(ctx, key.ID)
	require.NoError(t, err)
	require.Equal(t, "after", afterNoop.Name)

	// Explicit reset declarations still clear quota_used and rate-limit usage.
	afterNoop.QuotaUsed = 0
	afterNoop.Usage5h = 0
	afterNoop.Usage1d = 0
	afterNoop.Usage7d = 0
	afterNoop.Window5hStart = nil
	afterNoop.Window1dStart = nil
	afterNoop.Window7dStart = nil
	require.NoError(t, repo.Update(ctx, afterNoop, service.APIKeyUpdateFields{QuotaUsed: true, RateLimitUsage: true}))

	afterReset, err := repo.GetByID(ctx, key.ID)
	require.NoError(t, err)
	require.Zero(t, afterReset.QuotaUsed)
	require.Zero(t, afterReset.Usage5h)
	require.Zero(t, afterReset.Usage1d)
	require.Zero(t, afterReset.Usage7d)
	require.Nil(t, afterReset.Window5hStart)
}

func TestAPIKeyRepositoryUpdate_ConcurrentMetadataAndQuotaDoNotClobber_SQLite(t *testing.T) {
	repo, client := newAPIKeyRepoSQLite(t)
	ctx := context.Background()
	user := mustCreateAPIKeyRepoUser(t, ctx, client, "concurrent-apikey@example.com")

	key := &service.APIKey{
		UserID: user.ID,
		Key:    "sk-concurrent-apikey",
		Name:   "initial",
		Status: service.StatusActive,
		Quota:  1000,
	}
	require.NoError(t, repo.Create(ctx, key))

	const iterations = 10
	var wg sync.WaitGroup
	errCh := make(chan error, iterations*2)

	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range iterations {
			snap, err := repo.GetByID(ctx, key.ID)
			if err != nil {
				errCh <- err
				return
			}
			snap.Name = fmt.Sprintf("key-v%d", i+1)
			if err := repo.Update(ctx, snap, service.APIKeyUpdateFields{Name: true}); err != nil {
				errCh <- err
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for range iterations {
			if _, err := repo.IncrementQuotaUsed(ctx, key.ID, 2.5); err != nil {
				errCh <- err
				return
			}
		}
	}()
	wg.Wait()
	close(errCh)
	for err := range errCh {
		require.NoError(t, err)
	}

	got, err := repo.GetByID(ctx, key.ID)
	require.NoError(t, err)
	require.Equal(t, fmt.Sprintf("key-v%d", iterations), got.Name)
	require.InDelta(t, float64(iterations)*2.5, got.QuotaUsed, 1e-9)
}

func TestPromoCodeRepositoryUpdate_PreservesConcurrentUsedCount_SQLite(t *testing.T) {
	_, client := newAPIKeyRepoSQLite(t)
	promoRepo := NewPromoCodeRepository(client)
	ctx := context.Background()

	code := &service.PromoCode{
		Code:        "SAVE10",
		BonusAmount: 10,
		MaxUses:     5,
		UsedCount:   0,
		Status:      service.PromoCodeStatusActive,
		Notes:       "initial",
	}
	require.NoError(t, promoRepo.Create(ctx, code))

	stale, err := promoRepo.GetByID(ctx, code.ID)
	require.NoError(t, err)
	require.NoError(t, promoRepo.IncrementUsedCount(ctx, code.ID))

	stale.Notes = "updated-note"
	require.NoError(t, promoRepo.Update(ctx, stale))

	got, err := promoRepo.GetByID(ctx, code.ID)
	require.NoError(t, err)
	require.Equal(t, "updated-note", got.Notes)
	require.Equal(t, 1, got.UsedCount, "used_count must not be reverted by PromoCode.Update")
}
