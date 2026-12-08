package migrations

import (
	"strings"
	"testing"
)

func TestAuditLogsMigration300(t *testing.T) {
	raw, err := FS.ReadFile("300_audit_logs.sql")
	if err != nil {
		t.Fatalf("read 300_audit_logs.sql from embedded FS: %v", err)
	}
	sqlText := string(raw)

	requiredFragments := []string{
		"CREATE TABLE IF NOT EXISTS audit_logs",
		"id BIGSERIAL PRIMARY KEY",
		"created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()",
		"actor_user_id BIGINT",
		"actor_email VARCHAR(255) NOT NULL DEFAULT ''",
		"actor_role VARCHAR(32) NOT NULL DEFAULT ''",
		"auth_method VARCHAR(32) NOT NULL DEFAULT ''",
		"credential_masked VARCHAR(160) NOT NULL DEFAULT ''",
		"action VARCHAR(128) NOT NULL DEFAULT ''",
		"method VARCHAR(16) NOT NULL DEFAULT ''",
		"path VARCHAR(512) NOT NULL DEFAULT ''",
		"request_id VARCHAR(64) NOT NULL DEFAULT ''",
		"client_ip VARCHAR(64) NOT NULL DEFAULT ''",
		"user_agent VARCHAR(512) NOT NULL DEFAULT ''",
		"request_body TEXT NOT NULL DEFAULT ''",
		"status_code INT NOT NULL DEFAULT 0",
		"latency_ms BIGINT NOT NULL DEFAULT 0",
		"extra JSONB NOT NULL DEFAULT '{}'::jsonb",
		"CREATE INDEX IF NOT EXISTS idx_audit_logs_created_at_id",
		"ON audit_logs (created_at DESC, id DESC)",
		"CREATE INDEX IF NOT EXISTS idx_audit_logs_actor_created",
		"ON audit_logs (actor_user_id, created_at DESC)",
		"CREATE INDEX IF NOT EXISTS idx_audit_logs_action",
		"ON audit_logs (action)",
		"CREATE INDEX IF NOT EXISTS idx_audit_logs_client_ip",
		"ON audit_logs (client_ip)",
	}
	for _, fragment := range requiredFragments {
		if !strings.Contains(sqlText, fragment) {
			t.Fatalf("300_audit_logs.sql missing expected fragment %q", fragment)
		}
	}

	upper := strings.ToUpper(sqlText)
	if strings.Contains(upper, "CONCURRENTLY") {
		t.Fatalf("300_audit_logs.sql is a transactional migration and must not contain CONCURRENTLY")
	}
}
