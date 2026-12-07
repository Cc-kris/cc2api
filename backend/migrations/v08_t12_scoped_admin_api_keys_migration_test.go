//go:build unit

package migrations

import (
	"strings"
	"testing"
)

func TestScopedAdminAPIKeysMigration302(t *testing.T) {
	raw, err := FS.ReadFile("302_scoped_admin_api_keys.sql")
	if err != nil {
		t.Fatalf("read 302_scoped_admin_api_keys.sql from embedded FS: %v", err)
	}
	sqlText := string(raw)

	requiredFragments := []string{
		"CREATE TABLE IF NOT EXISTS scoped_admin_api_keys",
		"id VARCHAR(24) PRIMARY KEY",
		"name VARCHAR(100) NOT NULL",
		"description TEXT NOT NULL DEFAULT ''",
		"key_prefix VARCHAR(64) NOT NULL",
		"key_hash VARCHAR(64) NOT NULL",
		"enabled BOOLEAN NOT NULL DEFAULT TRUE",
		"expires_at TIMESTAMPTZ",
		"allowed_ips JSONB NOT NULL DEFAULT '[]'",
		"policy JSONB NOT NULL DEFAULT '{}'",
		"created_by BIGINT NOT NULL REFERENCES users(id)",
		"created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()",
		"updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()",
		"last_used_at TIMESTAMPTZ",
		"last_used_ip VARCHAR(64) NOT NULL DEFAULT ''",
		"revoked_at TIMESTAMPTZ",
		"ALTER TABLE scoped_admin_api_keys",
		"ADD COLUMN IF NOT EXISTS deleted_at TIMESTAMPTZ",
	}
	for _, fragment := range requiredFragments {
		if !strings.Contains(sqlText, fragment) {
			t.Fatalf("302_scoped_admin_api_keys.sql missing expected fragment %q", fragment)
		}
	}

	upper := strings.ToUpper(sqlText)
	if strings.Contains(upper, "CONCURRENTLY") {
		t.Fatalf("302_scoped_admin_api_keys.sql is a transactional migration and must not contain CONCURRENTLY")
	}
	if strings.Contains(strings.ToLower(sqlText), "audit_logs") {
		t.Fatalf("302_scoped_admin_api_keys.sql must not reference audit_logs")
	}
	for _, forbidden := range []string{"raw_key", "plain_key", "key_plain", "secret_key"} {
		if strings.Contains(strings.ToLower(sqlText), forbidden) {
			t.Fatalf("302_scoped_admin_api_keys.sql must not store plaintext key column %q", forbidden)
		}
	}
}
