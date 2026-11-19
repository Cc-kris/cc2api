//go:build integration

package repository

import (
	"context"
	"database/sql"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

func TestMigrations262And263BackfillGrokSearchPrices(t *testing.T) {
	tx := testTx(t)
	ctx := context.Background()
	exec := func(query string, args ...any) {
		_, err := tx.ExecContext(ctx, query, args...)
		require.NoError(t, err)
	}
	migrate := func(file string) {
		body, err := migrations.FS.ReadFile(file)
		require.NoError(t, err)
		exec(string(body))
	}
	const column = "262_group_search_price_per_1k.sql"
	const backfill = "263_backfill_group_search_price_from_x_search_setting.sql"
	exec(`CREATE TEMP TABLE groups (id int primary key, platform text, deleted_at timestamptz);
		CREATE TEMP TABLE settings (key text primary key, value text);`)
	migrate(column)
	migrate(column)
	exec(`INSERT INTO groups VALUES
		(1, 'grok', NULL, NULL), (2, 'grok', NULL, 3.33333333),
		(3, 'grok', NULL, 0), (4, 'openai', NULL, NULL), (5, 'grok', now(), NULL);
		INSERT INTO settings VALUES ('x_search_price_per_request', '');`)
	price := func(id int) sql.NullString {
		var got sql.NullString
		require.NoError(t, tx.QueryRowContext(ctx, "SELECT search_price_per_1k::text FROM groups WHERE id=$1", id).Scan(&got))
		return got
	}
	for _, invalid := range []string{"", "  ", "NaN", "-1", "1e10", "0", "1000000000", "999999999999999999999999"} {
		exec("UPDATE settings SET value=$1", invalid)
		migrate(backfill)
		require.False(t, price(1).Valid, "legacy value %q", invalid)
	}
	exec("UPDATE settings SET value='0.012'")
	migrate(backfill)
	exec("UPDATE settings SET value='0.01'")
	exec("INSERT INTO groups VALUES (6, 'grok', NULL, NULL)")
	migrate(backfill)
	migrate(backfill)
	require.Equal(t, sql.NullString{String: "12.00000000", Valid: true}, price(1))
	require.Equal(t, sql.NullString{String: "10.00000000", Valid: true}, price(6))
	require.Equal(t, sql.NullString{String: "3.33333333", Valid: true}, price(2))
	require.Equal(t, sql.NullString{String: "0.00000000", Valid: true}, price(3))
	require.False(t, price(4).Valid)
	require.False(t, price(5).Valid)
	var legacy string
	require.NoError(t, tx.QueryRowContext(ctx, "SELECT value FROM settings WHERE key='x_search_price_per_request'").Scan(&legacy))
	require.Equal(t, "0.01", legacy)
}

func TestGroupSearchPriceRepositoryDecimalRoundTrip(t *testing.T) {
	ctx := context.Background()
	client := testEntTx(t).Client()
	repo := newGroupRepositoryWithSQL(client, nil)
	price := decimal.RequireFromString("999999999999.12345678")
	group := &service.Group{
		Name: t.Name(), Platform: service.PlatformGrok, Status: service.StatusActive,
		SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: 1,
		SearchPricePer1K: &price,
	}
	require.NoError(t, repo.Create(ctx, group))
	got, err := repo.GetByIDLite(ctx, group.ID)
	require.NoError(t, err)
	require.NotNil(t, got.SearchPricePer1K)
	require.True(t, price.Equal(*got.SearchPricePer1K))
	zero := decimal.Zero
	got.SearchPricePer1K = &zero
	require.NoError(t, repo.Update(ctx, got))
	got, err = repo.GetByIDLite(ctx, group.ID)
	require.NoError(t, err)
	require.NotNil(t, got.SearchPricePer1K)
	require.True(t, got.SearchPricePer1K.IsZero())
	got.SearchPricePer1K = nil
	require.NoError(t, repo.Update(ctx, got))
	got, err = repo.GetByIDLite(ctx, group.ID)
	require.NoError(t, err)
	require.Nil(t, got.SearchPricePer1K)
}
