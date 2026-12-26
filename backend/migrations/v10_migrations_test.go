package migrations

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	"entgo.io/ent/dialect"
	entmigrate "github.com/Wei-Shaw/sub2api/ent/migrate"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

func TestV10MigrationsLedgerEmbedAndChecksums(t *testing.T) {
	entries, err := FS.ReadDir(".")
	require.NoError(t, err)

	want := []struct {
		name  string
		nonTx bool
	}{
		{name: "345_payment_order_bonus_amount.sql", nonTx: false},
		{name: "346_payment_order_fx_version.sql", nonTx: false},
		{name: "347_ops_error_logs_user_time_idx_notx.sql", nonTx: true},
		{name: "348_affiliate_ledger_operation_id.sql", nonTx: false},
		{name: "349_v10_settings_seed.sql", nonTx: false},
		{name: "350_subscription_plan_currency.sql", nonTx: false},
		{name: "351_usage_logs_api_key_latest_ip_notx.sql", nonTx: true},
		{name: "352_add_usage_logs_long_context_billing_applied.sql", nonTx: false},
	}

	seenChecksums := make(map[string]string, len(want))
	for _, tc := range want {
		raw, err := FS.ReadFile(tc.name)
		require.NoErrorf(t, err, "missing embedded V10 migration %s", tc.name)

		trimmed := strings.TrimSpace(string(raw))
		require.NotEmptyf(t, trimmed, "empty V10 migration %s", tc.name)

		sum := sha256.Sum256([]byte(trimmed))
		checksum := hex.EncodeToString(sum[:])
		require.Len(t, checksum, 64)
		prev, dup := seenChecksums[checksum]
		require.Falsef(t, dup, "migration %s has duplicate checksum with %s", tc.name, prev)
		seenChecksums[checksum] = tc.name

		upper := strings.ToUpper(trimmed)
		if tc.nonTx {
			require.Truef(t, strings.HasSuffix(tc.name, "_notx.sql"), "%s must end with _notx.sql", tc.name)
			require.Containsf(t, upper, "CONCURRENTLY", "%s must use CONCURRENTLY", tc.name)
			require.NotContainsf(t, upper, "BEGIN", "%s must not contain transaction control", tc.name)
			require.NotContainsf(t, upper, "COMMIT", "%s must not contain transaction control", tc.name)
			require.NotContainsf(t, upper, "ROLLBACK", "%s must not contain transaction control", tc.name)
		} else {
			require.Falsef(t, strings.HasSuffix(tc.name, "_notx.sql"), "%s must not have _notx.sql suffix", tc.name)
			require.NotContainsf(t, upper, "CONCURRENTLY", "%s must not use CONCURRENTLY without _notx.sql", tc.name)
		}
	}

	// 353-359 remain reserved and unused per V10 tech-design Section 4.
	for _, entry := range entries {
		name := entry.Name()
		for n := 353; n <= 359; n++ {
			prefix := fmt.Sprintf("%d_", n)
			require.Falsef(t, strings.HasPrefix(name, prefix), "reserved migration number %d used by %s", n, name)
		}
	}
}

func TestV10Migration345PaymentOrderBonusAmountShape(t *testing.T) {
	raw, err := FS.ReadFile("345_payment_order_bonus_amount.sql")
	require.NoError(t, err)

	sqlText := strings.ToLower(strings.Join(strings.Fields(string(raw)), " "))
	require.Contains(t, sqlText, "alter table payment_orders add column if not exists bonus_amount decimal(20,2) not null default 0")
}

func TestV10Migration346PaymentOrderFXVersionShape(t *testing.T) {
	raw, err := FS.ReadFile("346_payment_order_fx_version.sql")
	require.NoError(t, err)

	sqlText := strings.ToLower(strings.Join(strings.Fields(string(raw)), " "))
	require.Contains(t, sqlText, "alter table payment_orders")
	require.Contains(t, sqlText, "add column if not exists fx_rate_version_id bigint references finance_fx_rate_versions(id) on delete restrict")
	require.Contains(t, sqlText, "add column if not exists fx_rate_to_usd decimal(20,10)")
}

func TestV10Migration347OpsErrorLogsUserTimeIndexShape(t *testing.T) {
	raw, err := FS.ReadFile("347_ops_error_logs_user_time_idx_notx.sql")
	require.NoError(t, err)

	sqlText := strings.Join(strings.Fields(string(raw)), " ")
	require.Contains(t, sqlText, "CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_ops_error_logs_user_time")
	require.Contains(t, sqlText, "ON ops_error_logs (user_id, created_at DESC)")
	require.Contains(t, sqlText, "WHERE user_id IS NOT NULL")
}

func TestV10Migration348AffiliateLedgerOperationIDShape(t *testing.T) {
	raw, err := FS.ReadFile("348_affiliate_ledger_operation_id.sql")
	require.NoError(t, err)

	sqlText := strings.ToLower(strings.Join(strings.Fields(string(raw)), " "))
	require.Contains(t, sqlText, "alter table user_affiliate_ledger add column if not exists operation_id varchar(64)")
	require.Contains(t, sqlText, "create unique index if not exists idx_user_affiliate_ledger_operation_id on user_affiliate_ledger (operation_id) where operation_id is not null and operation_id <> ''")
}

func TestV10Migration349SettingsSeedShapeAndMappingSemantics(t *testing.T) {
	raw, err := FS.ReadFile("349_v10_settings_seed.sql")
	require.NoError(t, err)

	sqlText := strings.Join(strings.Fields(string(raw)), " ")
	lower := strings.ToLower(sqlText)
	require.Contains(t, lower, "insert into settings (key, value, updated_at)")
	require.Contains(t, lower, "on conflict (key) do nothing")
	require.NotContains(t, lower, "do update", "settings seed must never overwrite existing admin configuration")

	for _, key := range []string{
		"ALIPAY_MOBILE_PRECREATE_DEEP_LINK",
		"SUBSCRIPTION_CNY_CONVERSION_ENABLED",
		"allow_user_view_error_requests",
		"usage_ip_geo_enabled",
		"compact_home_enabled",
		"affiliate_admin_recharge_enabled",
		"subscription_enabled",
		"purchase_subscription_enabled",
	} {
		require.Containsf(t, sqlText, "'"+key+"'", "349_v10_settings_seed.sql must reference key %s", key)
	}
	require.Contains(t, lower, "case when value = 'false' then 'false' else 'true' end")

	// Offline behavioral check of the actual 349 SQL statements (replacing NOW() with CURRENT_TIMESTAMP for SQLite).
	sqliteSQL := strings.ReplaceAll(string(raw), "NOW()", "CURRENT_TIMESTAMP")

	runScenario := func(t *testing.T, initial map[string]string) map[string]string {
		t.Helper()
		db, err := sql.Open("sqlite", ":memory:")
		require.NoError(t, err)
		defer func() { _ = db.Close() }()

		_, err = db.Exec(`
			CREATE TABLE settings (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				key VARCHAR(100) NOT NULL UNIQUE,
				value TEXT NOT NULL,
				updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
			);
		`)
		require.NoError(t, err)

		for k, v := range initial {
			_, err = db.Exec(`INSERT INTO settings (key, value, updated_at) VALUES (?, ?, CURRENT_TIMESTAMP)`, k, v)
			require.NoError(t, err)
		}

		// Replay migration twice to verify idempotency.
		_, err = db.Exec(sqliteSQL)
		require.NoError(t, err)
		_, err = db.Exec(sqliteSQL)
		require.NoError(t, err)

		rows, err := db.Query(`SELECT key, value FROM settings`)
		require.NoError(t, err)
		defer func() { _ = rows.Close() }()

		got := make(map[string]string)
		for rows.Next() {
			var k, v string
			require.NoError(t, rows.Scan(&k, &v))
			got[k] = v
		}
		require.NoError(t, rows.Err())
		return got
	}

	t.Run("fresh_database_defaults", func(t *testing.T) {
		got := runScenario(t, nil)
		require.Equal(t, "false", got["ALIPAY_MOBILE_PRECREATE_DEEP_LINK"])
		require.Equal(t, "false", got["SUBSCRIPTION_CNY_CONVERSION_ENABLED"])
		require.Equal(t, "false", got["allow_user_view_error_requests"])
		require.Equal(t, "false", got["usage_ip_geo_enabled"])
		require.Equal(t, "false", got["compact_home_enabled"])
		require.Equal(t, "false", got["affiliate_admin_recharge_enabled"])
		require.Equal(t, "true", got["subscription_enabled"])
	})

	t.Run("maps_legacy_purchase_subscription_enabled_false_to_subscription_enabled_false", func(t *testing.T) {
		got := runScenario(t, map[string]string{
			"purchase_subscription_enabled": "false",
		})
		require.Equal(t, "false", got["subscription_enabled"])
	})

	t.Run("maps_legacy_purchase_subscription_enabled_true_to_subscription_enabled_true", func(t *testing.T) {
		got := runScenario(t, map[string]string{
			"purchase_subscription_enabled": "true",
		})
		require.Equal(t, "true", got["subscription_enabled"])
	})

	t.Run("preserves_existing_explicit_admin_settings", func(t *testing.T) {
		got := runScenario(t, map[string]string{
			"purchase_subscription_enabled":      "false",
			"subscription_enabled":               "true",
			"ALIPAY_MOBILE_PRECREATE_DEEP_LINK":  "true",
			"compact_home_enabled":               "true",
			"affiliate_admin_recharge_enabled":   "true",
			"allow_user_view_error_requests":     "true",
			"SUBSCRIPTION_CNY_CONVERSION_ENABLED": "true",
			"usage_ip_geo_enabled":               "true",
		})
		require.Equal(t, "true", got["subscription_enabled"])
		require.Equal(t, "true", got["ALIPAY_MOBILE_PRECREATE_DEEP_LINK"])
		require.Equal(t, "true", got["compact_home_enabled"])
		require.Equal(t, "true", got["affiliate_admin_recharge_enabled"])
		require.Equal(t, "true", got["allow_user_view_error_requests"])
		require.Equal(t, "true", got["SUBSCRIPTION_CNY_CONVERSION_ENABLED"])
		require.Equal(t, "true", got["usage_ip_geo_enabled"])
	})
}

func TestV10Migration350SubscriptionPlanCurrencyShape(t *testing.T) {
	raw, err := FS.ReadFile("350_subscription_plan_currency.sql")
	require.NoError(t, err)

	sqlText := strings.ToLower(strings.Join(strings.Fields(string(raw)), " "))
	require.Contains(t, sqlText, "alter table subscription_plans add column if not exists currency varchar(3) not null default ''")
}

func TestV10Migration351UsageLogsAPIKeyLatestIPShape(t *testing.T) {
	raw, err := FS.ReadFile("351_usage_logs_api_key_latest_ip_notx.sql")
	require.NoError(t, err)

	sqlText := strings.Join(strings.Fields(string(raw)), " ")
	require.Contains(t, sqlText, "CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_usage_logs_api_key_latest_ip")
	require.Contains(t, sqlText, "ON usage_logs (api_key_id, created_at DESC, id DESC)")
	require.Contains(t, sqlText, "INCLUDE (ip_address)")
	require.Contains(t, sqlText, "WHERE ip_address IS NOT NULL AND ip_address <> ''")
}

func TestV10Migration352UsageLogsLongContextBillingAppliedShape(t *testing.T) {
	raw, err := FS.ReadFile("352_add_usage_logs_long_context_billing_applied.sql")
	require.NoError(t, err)

	sqlText := strings.ToLower(strings.Join(strings.Fields(string(raw)), " "))
	require.Contains(t, sqlText, "alter table usage_logs add column if not exists long_context_billing_applied boolean not null default false")
}

func TestV10GeneratedEntSchemaMatchesMigrationContract(t *testing.T) {
	paymentOrderCols := make(map[string]struct {
		nullable   bool
		defaultVal any
		pgType     string
		goTypeName string
	})
	for _, col := range entmigrate.PaymentOrdersColumns {
		paymentOrderCols[col.Name] = struct {
			nullable   bool
			defaultVal any
			pgType     string
			goTypeName string
		}{
			nullable:   col.Nullable,
			defaultVal: col.Default,
			pgType:     col.SchemaType[dialect.Postgres],
			goTypeName: col.Type.String(),
		}
	}

	bonusCol, ok := paymentOrderCols["bonus_amount"]
	require.True(t, ok, "payment_orders must contain bonus_amount column")
	require.False(t, bonusCol.nullable)
	require.Equal(t, 0, bonusCol.defaultVal)
	require.Equal(t, "decimal(20,2)", bonusCol.pgType)

	fxVersionCol, ok := paymentOrderCols["fx_rate_version_id"]
	require.True(t, ok, "payment_orders must contain fx_rate_version_id column")
	require.True(t, fxVersionCol.nullable)
	require.Equal(t, "int64", fxVersionCol.goTypeName)

	fxRateCol, ok := paymentOrderCols["fx_rate_to_usd"]
	require.True(t, ok, "payment_orders must contain fx_rate_to_usd column")
	require.True(t, fxRateCol.nullable)
	require.Equal(t, "decimal(20,10)", fxRateCol.pgType)

	var foundCurrency bool
	for _, col := range entmigrate.SubscriptionPlansColumns {
		if col.Name != "currency" {
			continue
		}
		foundCurrency = true
		require.False(t, col.Nullable)
		require.Equal(t, "", col.Default)
		require.Equal(t, int64(3), col.Size)
		require.Equal(t, "varchar(3)", col.SchemaType[dialect.Postgres])
	}
	require.True(t, foundCurrency, "subscription_plans must contain currency column")

	var foundLongContext bool
	for _, col := range entmigrate.UsageLogsColumns {
		if col.Name != "long_context_billing_applied" {
			continue
		}
		foundLongContext = true
		require.False(t, col.Nullable)
		require.Equal(t, false, col.Default)
	}
	require.True(t, foundLongContext, "usage_logs must contain long_context_billing_applied column")
}
