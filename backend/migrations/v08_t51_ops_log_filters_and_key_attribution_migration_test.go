package migrations

import (
	"os"
	"strings"
	"testing"
)

func TestOpsLogFiltersAndKeyAttributionMigrations310And311(t *testing.T) {
	raw310, err := os.ReadFile("310_ops_log_filters_and_key_attribution.sql")
	if err != nil {
		t.Fatalf("read 310 migration: %v", err)
	}
	sql310 := strings.TrimSpace(string(raw310))
	upper310 := strings.ToUpper(sql310)

	for _, required := range []string{
		"SET LOCAL lock_timeout = '5s';",
		"SET LOCAL statement_timeout = '10min';",
		"ALTER TABLE ops_system_logs",
		"ADD COLUMN IF NOT EXISTS host VARCHAR(255);",
		"ADD COLUMN IF NOT EXISTS api_key_id BIGINT;",
		"ALTER TABLE ops_error_logs",
		"ADD COLUMN IF NOT EXISTS api_key_prefix VARCHAR(32);",
	} {
		if !strings.Contains(sql310, required) {
			t.Fatalf("310 migration missing %q in:\n%s", required, sql310)
		}
	}

	for _, forbidden := range []string{
		"CONCURRENTLY",
		"DELETED_API_KEY_AUDITS",
		"ATTEMPTED_KEY_PREFIX",
		"DELETED_KEY_OWNER_USER_ID",
		"DELETED_KEY_NAME",
		"CREATE TABLE",
		"DROP ",
		"TRUNCATE ",
	} {
		if strings.Contains(upper310, forbidden) {
			t.Fatalf("310 migration must not contain %q:\n%s", forbidden, sql310)
		}
	}

	const file311 = "311_ops_system_log_filter_indexes_notx.sql"
	if !strings.HasSuffix(file311, "_notx.sql") {
		t.Fatalf("311 migration must use _notx.sql suffix")
	}
	raw311, err := os.ReadFile(file311)
	if err != nil {
		t.Fatalf("read 311 migration: %v", err)
	}
	sql311 := strings.TrimSpace(string(raw311))
	upper311 := strings.ToUpper(sql311)

	for _, required := range []string{
		"CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_ops_system_logs_host_created_at",
		"ON ops_system_logs (host, created_at DESC);",
		"CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_ops_system_logs_api_key_id_created_at",
		"ON ops_system_logs (api_key_id, created_at DESC);",
	} {
		if !strings.Contains(sql311, required) {
			t.Fatalf("311 migration missing %q in:\n%s", required, sql311)
		}
	}

	for _, forbidden := range []string{
		"BEGIN",
		"COMMIT",
		"ROLLBACK",
		"DELETED_API_KEY_AUDITS",
		"CREATE TABLE",
	} {
		if strings.Contains(upper311, forbidden) {
			t.Fatalf("311 migration must not contain %q:\n%s", forbidden, sql311)
		}
	}
}
