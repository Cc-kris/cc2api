package migrations

import (
	"os"
	"strings"
	"testing"
)

func TestAuthCacheInvalidationOutboxMigration309(t *testing.T) {
	raw, err := os.ReadFile("309_auth_cache_invalidation_outbox.sql")
	if err != nil {
		t.Fatalf("read 309 migration: %v", err)
	}
	sqlText := strings.TrimSpace(string(raw))
	upper := strings.ToUpper(sqlText)

	for _, required := range []string{
		"CREATE TABLE IF NOT EXISTS auth_cache_invalidation_outbox",
		"cache_key      CHAR(64) NOT NULL CHECK (cache_key ~ '^[0-9a-f]{64}$')",
		"idx_auth_cache_invalidation_outbox_available",
		"idx_auth_cache_invalidation_outbox_lease",
		"idx_auth_cache_invalidation_outbox_cache_key",
		"idx_auth_cache_invalidation_outbox_created_at",
		"encode(sha256(convert_to(raw_key, 'UTF8')), 'hex')",
		"trg_api_keys_auth_cache_invalidation",
		"trg_users_auth_cache_invalidation",
		"trg_groups_auth_cache_invalidation",
		"trg_user_allowed_groups_auth_cache_invalidation",
		"OLD.ip_whitelist",
		"OLD.ip_blacklist",
		"OLD.expires_at",
		"OLD.group_id",
		"NEW.group_id",
	} {
		if !strings.Contains(sqlText, required) {
			t.Fatalf("309 migration missing %q", required)
		}
	}

	for _, forbidden := range []string{
		"CONCURRENTLY",
		"DELETED_API_KEY_AUDITS",
		"OPS_INGRESS_REJECT",
		"QUOTA_USED IS DISTINCT",
		"LAST_USED_AT IS DISTINCT",
	} {
		if strings.Contains(upper, forbidden) {
			t.Fatalf("309 migration must not contain %q", forbidden)
		}
	}
}
