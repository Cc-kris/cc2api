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

	t.Run("SetBalance locks target row FOR UPDATE inside tx", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
		repo := newUserRepositoryWithSQL(client, db)

		mock.ExpectBegin()
		mock.ExpectQuery(`SELECT balance FROM users WHERE id = \$1 AND deleted_at IS NULL FOR UPDATE`).
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"balance"}).AddRow(7.0))
		mock.ExpectQuery(`UPDATE users SET balance = \$1, updated_at = NOW\(\) WHERE id = \$2 AND deleted_at IS NULL RETURNING balance`).
			WithArgs(2.0, int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"balance"}).AddRow(2.0))
		mock.ExpectCommit()

		change, err := repo.SetBalance(context.Background(), 7, 2.0)
		require.NoError(t, err)
		require.Equal(t, service.BalanceChange{Old: 7.0, New: 2.0}, change)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("SetBalance reuses enclosing transaction and locks row FOR UPDATE", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
		repo := newUserRepositoryWithSQL(client, db)

		mock.ExpectBegin()
		tx, err := client.Tx(context.Background())
		require.NoError(t, err)
		txCtx := dbent.NewTxContext(context.Background(), tx)

		mock.ExpectQuery(`SELECT balance FROM users WHERE id = \$1 AND deleted_at IS NULL FOR UPDATE`).
			WithArgs(int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"balance"}).AddRow(10.0))
		mock.ExpectQuery(`UPDATE users SET balance = \$1, updated_at = NOW\(\) WHERE id = \$2 AND deleted_at IS NULL RETURNING balance`).
			WithArgs(4.0, int64(7)).
			WillReturnRows(sqlmock.NewRows([]string{"balance"}).AddRow(4.0))
		mock.ExpectCommit()

		change, err := repo.SetBalance(txCtx, 7, 4.0)
		require.NoError(t, err)
		require.Equal(t, service.BalanceChange{Old: 10.0, New: 4.0}, change)
		require.NoError(t, tx.Commit())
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

// AC124: Interleaved updates on independent IP rules and rate-limit thresholds must never clobber each other.
func TestAPIKeyRepositoryUpdate_InterleavedIPAndRateLimitFieldsDoNotClobber_SQLite(t *testing.T) {
	repo, client := newAPIKeyRepoSQLite(t)
	ctx := context.Background()
	user := mustCreateAPIKeyRepoUser(t, ctx, client, "interleaved-apikey@example.com")

	key := &service.APIKey{
		UserID:      user.ID,
		Key:         "sk-interleaved",
		Name:        "interleaved",
		Status:      service.StatusActive,
		IPWhitelist: []string{"10.0.0.1"},
		IPBlacklist: []string{"203.0.113.1"},
		RateLimit5h: 10,
		RateLimit1d: 20,
		RateLimit7d: 30,
	}
	require.NoError(t, repo.Create(ctx, key))

	// Take two stale snapshots representing two concurrent editors.
	editorA, err := repo.GetByID(ctx, key.ID)
	require.NoError(t, err)
	editorB, err := repo.GetByID(ctx, key.ID)
	require.NoError(t, err)

	// Editor A updates only IPWhitelist and RateLimit5h.
	editorA.IPWhitelist = []string{"10.0.0.2"}
	editorA.RateLimit5h = 55
	require.NoError(t, repo.Update(ctx, editorA, service.APIKeyUpdateFields{IPWhitelist: true, RateLimit5h: true}))

	// Editor B (holding stale whitelist & 5h) updates only IPBlacklist, RateLimit1d, and RateLimit7d.
	editorB.IPBlacklist = []string{"203.0.113.99"}
	editorB.RateLimit1d = 110
	editorB.RateLimit7d = 770
	require.NoError(t, repo.Update(ctx, editorB, service.APIKeyUpdateFields{IPBlacklist: true, RateLimit1d: true, RateLimit7d: true}))

	got, err := repo.GetByID(ctx, key.ID)
	require.NoError(t, err)
	require.Equal(t, []string{"10.0.0.2"}, got.IPWhitelist, "blacklist update must not overwrite whitelist")
	require.Equal(t, []string{"203.0.113.99"}, got.IPBlacklist, "whitelist update must not overwrite blacklist")
	require.InDelta(t, 55, got.RateLimit5h, 1e-9, "1d/7d update must not overwrite 5h")
	require.InDelta(t, 110, got.RateLimit1d, 1e-9)
	require.InDelta(t, 770, got.RateLimit7d, 1e-9)
}

// P1-05 & AC177: Atomic DB auto-reactivation evaluates against live DB status and quota_used.
func TestAPIKeyRepositoryUpdate_AtomicAutoReactivateOnQuota_SQLite(t *testing.T) {
	repo, client := newAPIKeyRepoSQLite(t)
	ctx := context.Background()
	user := mustCreateAPIKeyRepoUser(t, ctx, client, "atomic-reactivate@example.com")

	t.Run("concurrent billing pushing quota_used past new quota prevents false reactivation", func(t *testing.T) {
		key := &service.APIKey{
			UserID:    user.ID,
			Key:       "sk-atomic-race",
			Name:      "race",
			Status:    service.StatusAPIKeyQuotaExhausted,
			Quota:     10,
			QuotaUsed: 12,
		}
		require.NoError(t, repo.Create(ctx, key))

		// Caller reads stale snapshot where quota_used=12 and prepares to set quota=13.
		stale, err := repo.GetByID(ctx, key.ID)
		require.NoError(t, err)

		// Concurrent billing increments quota_used to 15 before Update runs.
		_, err = repo.IncrementQuotaUsed(ctx, key.ID, 3)
		require.NoError(t, err)

		stale.Quota = 13
		stale.Status = service.StatusActive // optimistic local value must NOT override live DB check
		require.NoError(t, repo.Update(ctx, stale, service.APIKeyUpdateFields{Quota: true, AutoReactivateOnQuota: true}))
		require.Equal(t, service.StatusAPIKeyQuotaExhausted, stale.Status, "returned status must reflect live DB decision")

		got, err := repo.GetByID(ctx, key.ID)
		require.NoError(t, err)
		require.InDelta(t, 13, got.Quota, 1e-9)
		require.InDelta(t, 15, got.QuotaUsed, 1e-9)
		require.Equal(t, service.StatusAPIKeyQuotaExhausted, got.Status, "key must NOT falsely reactivate when live quota_used >= new quota")

		// Setting quota to unlimited (0) reactivates even though live quota_used is 15.
		stale.Quota = 0
		require.NoError(t, repo.Update(ctx, stale, service.APIKeyUpdateFields{Quota: true, AutoReactivateOnQuota: true}))
		require.Equal(t, service.StatusActive, stale.Status)

		gotUnlimited, err := repo.GetByID(ctx, key.ID)
		require.NoError(t, err)
		require.Zero(t, gotUnlimited.Quota)
		require.Equal(t, service.StatusActive, gotUnlimited.Status)
	})

	t.Run("concurrently disabled key is not reactivated by quota update", func(t *testing.T) {
		key := &service.APIKey{
			UserID:    user.ID,
			Key:       "sk-atomic-disabled",
			Name:      "disabled",
			Status:    service.StatusAPIKeyQuotaExhausted,
			Quota:     10,
			QuotaUsed: 12,
		}
		require.NoError(t, repo.Create(ctx, key))

		stale, err := repo.GetByID(ctx, key.ID)
		require.NoError(t, err)

		// Admin concurrently disables the key.
		_, err = client.APIKey.UpdateOneID(key.ID).SetStatus(service.StatusDisabled).Save(ctx)
		require.NoError(t, err)

		stale.Quota = 0
		stale.Status = service.StatusActive
		require.NoError(t, repo.Update(ctx, stale, service.APIKeyUpdateFields{Quota: true, AutoReactivateOnQuota: true}))
		require.Equal(t, service.StatusDisabled, stale.Status)

		got, err := repo.GetByID(ctx, key.ID)
		require.NoError(t, err)
		require.Equal(t, service.StatusDisabled, got.Status)
	})

	t.Run("AC177 quota boundary transitions with used=12", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			quota      float64
			wantStatus string
		}{
			{"quota 10 stays exhausted", 10, service.StatusAPIKeyQuotaExhausted},
			{"quota 12 stays exhausted", 12, service.StatusAPIKeyQuotaExhausted},
			{"quota 13 reactivates", 13, service.StatusActive},
			{"quota 0 reactivates", 0, service.StatusActive},
		} {
			t.Run(tc.name, func(t *testing.T) {
				key := &service.APIKey{
					UserID:    user.ID,
					Key:       "sk-ac177-" + tc.name,
					Name:      tc.name,
					Status:    service.StatusAPIKeyQuotaExhausted,
					Quota:     10,
					QuotaUsed: 12,
				}
				require.NoError(t, repo.Create(ctx, key))

				key.Quota = tc.quota
				require.NoError(t, repo.Update(ctx, key, service.APIKeyUpdateFields{Quota: true, AutoReactivateOnQuota: true}))
				require.Equal(t, tc.wantStatus, key.Status)

				got, err := repo.GetByID(ctx, key.ID)
				require.NoError(t, err)
				require.Equal(t, tc.wantStatus, got.Status)
			})
		}
	})

	t.Run("combined expiry and quota update preserves concurrent disabled status", func(t *testing.T) {
		past := time.Now().UTC().Add(-time.Hour)
		future := time.Now().UTC().Add(24 * time.Hour)
		key := &service.APIKey{
			UserID:    user.ID,
			Key:       "sk-combined-disabled-race",
			Name:      "combined-disabled",
			Status:    service.StatusAPIKeyExpired,
			Quota:     10,
			QuotaUsed: 12,
			ExpiresAt: &past,
		}
		require.NoError(t, repo.Create(ctx, key))

		stale, err := repo.GetByID(ctx, key.ID)
		require.NoError(t, err)

		// Admin concurrently disables the key.
		_, err = client.APIKey.UpdateOneID(key.ID).SetStatus(service.StatusDisabled).Save(ctx)
		require.NoError(t, err)

		stale.ExpiresAt = &future
		stale.Quota = 50
		stale.Status = service.StatusActive // optimistic local value must NOT override live disabled status
		require.NoError(t, repo.Update(ctx, stale, service.APIKeyUpdateFields{
			Quota:                  true,
			ExpiresAt:              true,
			AutoReactivateOnQuota:  true,
			AutoReactivateOnExpiry: true,
		}))
		require.Equal(t, service.StatusDisabled, stale.Status)

		got, err := repo.GetByID(ctx, key.ID)
		require.NoError(t, err)
		require.Equal(t, service.StatusDisabled, got.Status, "concurrent disabled status must not be clobbered by combined expiry+quota update")
	})

	t.Run("combined expiry and quota update preserves concurrent quota_exhausted when billing exceeds new quota", func(t *testing.T) {
		past := time.Now().UTC().Add(-time.Hour)
		future := time.Now().UTC().Add(24 * time.Hour)
		key := &service.APIKey{
			UserID:    user.ID,
			Key:       "sk-combined-quota-race",
			Name:      "combined-quota",
			Status:    service.StatusAPIKeyExpired,
			Quota:     10,
			QuotaUsed: 12,
			ExpiresAt: &past,
		}
		require.NoError(t, repo.Create(ctx, key))

		stale, err := repo.GetByID(ctx, key.ID)
		require.NoError(t, err)

		// Concurrent billing pushes quota_used to 15 and marks status quota_exhausted.
		_, err = client.APIKey.UpdateOneID(key.ID).
			SetQuotaUsed(15).
			SetStatus(service.StatusAPIKeyQuotaExhausted).
			Save(ctx)
		require.NoError(t, err)

		stale.ExpiresAt = &future
		stale.Quota = 13 // stale caller thought 13 > 12, but live DB quota_used is 15
		stale.Status = service.StatusActive
		require.NoError(t, repo.Update(ctx, stale, service.APIKeyUpdateFields{
			Quota:                  true,
			ExpiresAt:              true,
			AutoReactivateOnQuota:  true,
			AutoReactivateOnExpiry: true,
		}))
		require.Equal(t, service.StatusAPIKeyQuotaExhausted, stale.Status)

		got, err := repo.GetByID(ctx, key.ID)
		require.NoError(t, err)
		require.Equal(t, service.StatusAPIKeyQuotaExhausted, got.Status, "must not activate when live quota_used >= new quota")
	})

	t.Run("expiry-only and combined reactivation respect live quota and expiry constraints", func(t *testing.T) {
		past := time.Now().UTC().Add(-time.Hour)
		future := time.Now().UTC().Add(24 * time.Hour)

		// 1. Expired key with exhausted quota: clearing expiry alone must NOT activate.
		exhaustedExpired := &service.APIKey{
			UserID:    user.ID,
			Key:       "sk-expired-still-exhausted",
			Name:      "expired-still-exhausted",
			Status:    service.StatusAPIKeyExpired,
			Quota:     10,
			QuotaUsed: 12,
			ExpiresAt: &past,
		}
		require.NoError(t, repo.Create(ctx, exhaustedExpired))
		exhaustedExpired.ExpiresAt = nil
		require.NoError(t, repo.Update(ctx, exhaustedExpired, service.APIKeyUpdateFields{
			ExpiresAt:              true,
			AutoReactivateOnExpiry: true,
		}))
		require.Equal(t, service.StatusAPIKeyExpired, exhaustedExpired.Status)

		// 2. Same key now raises quota above 12 AND clears expiry -> reactivates cleanly.
		exhaustedExpired.Quota = 20
		exhaustedExpired.ExpiresAt = &future
		require.NoError(t, repo.Update(ctx, exhaustedExpired, service.APIKeyUpdateFields{
			Quota:                  true,
			ExpiresAt:              true,
			AutoReactivateOnQuota:  true,
			AutoReactivateOnExpiry: true,
		}))
		require.Equal(t, service.StatusActive, exhaustedExpired.Status)

		// 3. Expired key with available quota: extending expiry to future reactivates; past stays expired.
		expiredOnly := &service.APIKey{
			UserID:    user.ID,
			Key:       "sk-expired-only",
			Name:      "expired-only",
			Status:    service.StatusAPIKeyExpired,
			Quota:     0,
			ExpiresAt: &past,
		}
		require.NoError(t, repo.Create(ctx, expiredOnly))
		stillPast := time.Now().UTC().Add(-5 * time.Minute)
		expiredOnly.ExpiresAt = &stillPast
		require.NoError(t, repo.Update(ctx, expiredOnly, service.APIKeyUpdateFields{
			ExpiresAt:              true,
			AutoReactivateOnExpiry: true,
		}))
		require.Equal(t, service.StatusAPIKeyExpired, expiredOnly.Status)

		expiredOnly.ExpiresAt = &future
		require.NoError(t, repo.Update(ctx, expiredOnly, service.APIKeyUpdateFields{
			ExpiresAt:              true,
			AutoReactivateOnExpiry: true,
		}))
		require.Equal(t, service.StatusActive, expiredOnly.Status)

		// 4. Quota-exhausted key whose expires_at is already in the past: quota-only update must NOT activate.
		quotaExhaustedAndPast := &service.APIKey{
			UserID:    user.ID,
			Key:       "sk-quota-and-past",
			Name:      "quota-and-past",
			Status:    service.StatusAPIKeyQuotaExhausted,
			Quota:     10,
			QuotaUsed: 12,
			ExpiresAt: &past,
		}
		require.NoError(t, repo.Create(ctx, quotaExhaustedAndPast))
		quotaExhaustedAndPast.Quota = 0
		require.NoError(t, repo.Update(ctx, quotaExhaustedAndPast, service.APIKeyUpdateFields{
			Quota:                 true,
			AutoReactivateOnQuota: true,
		}))
		require.Equal(t, service.StatusAPIKeyQuotaExhausted, quotaExhaustedAndPast.Status)
	})
}

func TestGroupRepositoryListAll_IncludesInactiveAndFiltersPlatform_SQLite(t *testing.T) {
	_, client := newAPIKeyRepoSQLite(t)
	groupRepo := newGroupRepositoryWithSQL(client, nil)
	ctx := context.Background()

	client.Group.Create().SetName("openai-active").SetPlatform(service.PlatformOpenAI).SetStatus(service.StatusActive).SetSortOrder(1).SaveX(ctx)
	client.Group.Create().SetName("openai-disabled").SetPlatform(service.PlatformOpenAI).SetStatus(service.StatusDisabled).SetSortOrder(2).SaveX(ctx)
	client.Group.Create().SetName("gemini-disabled").SetPlatform(service.PlatformGemini).SetStatus(service.StatusDisabled).SetSortOrder(3).SaveX(ctx)

	all, err := groupRepo.ListAll(ctx, "")
	require.NoError(t, err)
	require.Len(t, all, 3)

	openaiOnly, err := groupRepo.ListAll(ctx, service.PlatformOpenAI)
	require.NoError(t, err)
	require.Len(t, openaiOnly, 2)
	require.Equal(t, "openai-active", openaiOnly[0].Name)
	require.Equal(t, "openai-disabled", openaiOnly[1].Name)
}
