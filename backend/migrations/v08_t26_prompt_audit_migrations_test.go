package migrations

import (
	"strings"
	"testing"
)

func TestPromptAuditMigration304(t *testing.T) {
	raw, err := FS.ReadFile("304_prompt_audit.sql")
	if err != nil {
		t.Fatalf("read 304_prompt_audit.sql from embedded FS: %v", err)
	}
	sqlText := string(raw)

	requiredFragments := []string{
		"CREATE TABLE IF NOT EXISTS prompt_audit_jobs",
		"user_id               BIGINT REFERENCES users(id) ON DELETE SET NULL",
		"api_key_id            BIGINT REFERENCES api_keys(id) ON DELETE SET NULL",
		"group_id              BIGINT REFERENCES groups(id) ON DELETE SET NULL",
		"execution_mode        VARCHAR(32) NOT NULL DEFAULT 'async_audit'",
		"CONSTRAINT chk_prompt_audit_jobs_status",
		"CONSTRAINT chk_prompt_audit_jobs_execution_mode",
		"CONSTRAINT chk_prompt_audit_jobs_nonnegative",
		"CREATE TABLE IF NOT EXISTS prompt_audit_events",
		"job_id                   BIGINT NOT NULL REFERENCES prompt_audit_jobs(id) ON DELETE CASCADE",
		"CONSTRAINT chk_prompt_audit_events_decision",
		"CONSTRAINT chk_prompt_audit_events_risk_level",
		"CONSTRAINT chk_prompt_audit_events_action",
		"CREATE INDEX IF NOT EXISTS idx_prompt_audit_jobs_schedule",
		"CREATE INDEX IF NOT EXISTS idx_prompt_audit_jobs_request",
		"CREATE INDEX IF NOT EXISTS idx_prompt_audit_jobs_user_created",
		"CREATE INDEX IF NOT EXISTS idx_prompt_audit_jobs_api_key_created",
		"CREATE INDEX IF NOT EXISTS idx_prompt_audit_jobs_group_created",
		"CREATE INDEX IF NOT EXISTS idx_prompt_audit_jobs_prompt_hash",
		"CREATE INDEX IF NOT EXISTS idx_prompt_audit_jobs_created",
		"CREATE INDEX IF NOT EXISTS idx_prompt_audit_events_job",
		"CREATE INDEX IF NOT EXISTS idx_prompt_audit_events_request",
		"CREATE INDEX IF NOT EXISTS idx_prompt_audit_events_decision_created",
		"CREATE INDEX IF NOT EXISTS idx_prompt_audit_events_risk_created",
		"CREATE INDEX IF NOT EXISTS idx_prompt_audit_events_user_created",
		"CREATE INDEX IF NOT EXISTS idx_prompt_audit_events_api_key_created",
		"CREATE INDEX IF NOT EXISTS idx_prompt_audit_events_group_created",
		"CREATE INDEX IF NOT EXISTS idx_prompt_audit_events_prompt_hash",
		"CREATE INDEX IF NOT EXISTS idx_prompt_audit_events_created",
	}
	for _, fragment := range requiredFragments {
		if !strings.Contains(sqlText, fragment) {
			t.Fatalf("304_prompt_audit.sql missing expected fragment %q", fragment)
		}
	}

	upper := strings.ToUpper(sqlText)
	if strings.Contains(upper, "CONCURRENTLY") {
		t.Fatalf("304_prompt_audit.sql is a transactional migration and must not contain CONCURRENTLY")
	}
}

func TestPromptAuditFullPromptMigration305(t *testing.T) {
	raw, err := FS.ReadFile("305_prompt_audit_full_prompt.sql")
	if err != nil {
		t.Fatalf("read 305_prompt_audit_full_prompt.sql from embedded FS: %v", err)
	}
	sqlText := string(raw)

	requiredFragments := []string{
		"ALTER TABLE prompt_audit_events",
		"ADD COLUMN IF NOT EXISTS full_prompt TEXT NOT NULL DEFAULT ''",
	}
	for _, fragment := range requiredFragments {
		if !strings.Contains(sqlText, fragment) {
			t.Fatalf("305_prompt_audit_full_prompt.sql missing expected fragment %q", fragment)
		}
	}

	upper := strings.ToUpper(sqlText)
	if strings.Contains(upper, "CONCURRENTLY") {
		t.Fatalf("305_prompt_audit_full_prompt.sql is a transactional migration and must not contain CONCURRENTLY")
	}
}
