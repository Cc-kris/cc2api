package migrations

import (
	"strings"
	"testing"

	entmigrate "github.com/Wei-Shaw/sub2api/ent/migrate"
	"github.com/stretchr/testify/require"
)

func TestV09T02MigrationLedgerAndBoundaries(t *testing.T) {
	entries, err := FS.ReadDir(".")
	require.NoError(t, err)

	want := []string{
		"320_composite_model_routes.sql",
		"321_group_peak_rate.sql",
		"322_group_profit_control.sql",
		"323_channel_reasoning_effort_multipliers.sql",
		"325_group_i18n.sql",
		"326_user_restrict_public_groups.sql",
		"327_group_model_allowlist.sql",
		"328_proxy_expiry_fallback.sql",
		"328a_account_proxy_fallback_origin_idx_notx.sql",
		"329_channel_monitor_jitter.sql",
		"330_enable_gemini_image_generation_groups.sql",
		"333_admin_duplicate_operations.sql",
	}
	for _, name := range want {
		_, err := FS.ReadFile(name)
		require.NoErrorf(t, err, "missing T02 migration %s", name)
	}
	// 331 and 334 belong to other V09 cards and may be integrated independently.
	// 324 and 332 remain unused because main already has 281 and 280.
	for _, entry := range entries {
		name := entry.Name()
		require.Falsef(t, strings.HasPrefix(name, "324_") || strings.HasPrefix(name, "332_"), "reserved migration number used by %s", name)
	}
}

func TestV09T02AdminDuplicateOperationsShape(t *testing.T) {
	raw, err := FS.ReadFile("333_admin_duplicate_operations.sql")
	require.NoError(t, err)
	sql := strings.ToLower(string(raw))

	require.Contains(t, sql, "operation_id varchar(64) primary key")
	require.Contains(t, sql, "resource_kind varchar(40) not null")
	require.Contains(t, sql, "fingerprint varchar(64) not null")
	require.Contains(t, sql, "target_id bigint not null")
	require.Contains(t, sql, "created_at timestamptz not null default now()")
	require.NotContains(t, sql, " references ")
	require.NotContains(t, sql, "ttl")
	require.NotContains(t, sql, "cascade")
	require.NotContains(t, sql, "idempotency")
	require.NotContains(t, sql, "credential")
}

func TestV09T02GeneratedEntSchemaMatchesMigrationContract(t *testing.T) {
	operationTable := entmigrate.AdminDuplicateOperationsTable
	require.Equal(t, "admin_duplicate_operations", operationTable.Name)
	require.Empty(t, operationTable.ForeignKeys)
	require.Len(t, operationTable.Columns, 5)
	require.Equal(t, "operation_id", operationTable.PrimaryKey[0].Name)
	require.Equal(t, "operation_id", entmigrate.AdminDuplicateOperationsColumns[0].Name)
	require.Equal(t, "string", entmigrate.AdminDuplicateOperationsColumns[0].Type.String())

	var backupProxyColumnUnique bool
	for _, column := range entmigrate.ProxiesColumns {
		if column.Name == "backup_proxy_id" {
			backupProxyColumnUnique = column.Unique
		}
	}
	require.False(t, backupProxyColumnUnique, "multiple proxies may share a backup proxy")
}

func TestV09T02MigrationResponsibilities(t *testing.T) {
	allowlist, err := FS.ReadFile("327_group_model_allowlist.sql")
	require.NoError(t, err)
	allowlistSQL := strings.ToLower(string(allowlist))
	require.Contains(t, allowlistSQL, "model_allowlist")
	require.NotContains(t, allowlistSQL, "models_list_config")
	require.NotContains(t, allowlistSQL, "drop column")

	oldDisplay, err := FS.ReadFile("280_group_models_list_config.sql")
	require.NoError(t, err)
	require.Contains(t, strings.ToLower(string(oldDisplay)), "models_list_config")

	proxy, err := FS.ReadFile("328_proxy_expiry_fallback.sql")
	require.NoError(t, err)
	proxySQL := strings.ToLower(string(proxy))
	require.Contains(t, proxySQL, "proxies_backup_proxy_id_idx")
	require.NotContains(t, proxySQL, "accounts_proxy_fallback_origin_id_idx")

	proxyOrigin, err := FS.ReadFile("328a_account_proxy_fallback_origin_idx_notx.sql")
	require.NoError(t, err)
	proxyOriginSQL := strings.ToLower(string(proxyOrigin))
	require.Contains(t, proxyOriginSQL, "create index concurrently if not exists accounts_proxy_fallback_origin_id_idx")
	require.Contains(t, proxyOriginSQL, "on accounts (proxy_fallback_origin_id)")
}
