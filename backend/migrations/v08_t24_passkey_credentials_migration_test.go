//go:build unit

package migrations

import (
	"strings"
	"testing"
)

func TestV08T24PasskeyCredentialsMigration(t *testing.T) {
	raw, err := FS.ReadFile("303_passkey_credentials.sql")
	if err != nil {
		t.Fatalf("read 303_passkey_credentials.sql: %v", err)
	}
	sql := string(raw)
	if strings.Contains(strings.ToUpper(sql), "CONCURRENTLY") {
		t.Fatalf("migration must not use CONCURRENTLY inside transaction")
	}

	requiredFragments := []string{
		"CREATE TABLE IF NOT EXISTS passkey_user_handles",
		"user_id BIGINT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE",
		"user_handle BYTEA NOT NULL UNIQUE",
		"CREATE TABLE IF NOT EXISTS passkey_credentials",
		"user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE",
		"credential_id BYTEA NOT NULL UNIQUE",
		"name VARCHAR(100) NOT NULL DEFAULT 'Passkey'",
		"credential_data JSONB NOT NULL",
		"last_used_at TIMESTAMPTZ NULL",
		"CREATE INDEX IF NOT EXISTS passkey_credentials_user_id_idx",
		"CREATE INDEX IF NOT EXISTS passkey_credentials_last_used_at_idx",
	}
	for _, fragment := range requiredFragments {
		if !strings.Contains(sql, fragment) {
			t.Fatalf("migration missing expected fragment: %q", fragment)
		}
	}
}
