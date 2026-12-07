package migrations

import (
	"os"
	"strings"
	"testing"
)

func TestContentModerationMatchedKeywordMigration306(t *testing.T) {
	raw, err := os.ReadFile("306_content_moderation_matched_keyword.sql")
	if err != nil {
		t.Fatalf("read 306 migration: %v", err)
	}
	sqlText := strings.TrimSpace(string(raw))
	if !strings.Contains(sqlText, "ALTER TABLE content_moderation_logs ADD COLUMN IF NOT EXISTS matched_keyword VARCHAR(255) NOT NULL DEFAULT ''") {
		t.Fatalf("unexpected 306 migration SQL: %s", sqlText)
	}
}

func TestContentModerationEngineMetaMigration307(t *testing.T) {
	raw, err := os.ReadFile("307_content_moderation_engine_meta.sql")
	if err != nil {
		t.Fatalf("read 307 migration: %v", err)
	}
	sqlText := strings.TrimSpace(string(raw))
	upper := strings.ToUpper(sqlText)
	if !strings.Contains(sqlText, "ALTER TABLE content_moderation_logs ADD COLUMN IF NOT EXISTS engine_meta JSONB;") {
		t.Fatalf("unexpected 307 migration SQL: %s", sqlText)
	}
	for _, forbidden := range []string{"NOT NULL", "DEFAULT", "CHECK", "DROP", "UPDATE"} {
		if strings.Contains(upper, forbidden) {
			t.Fatalf("307 migration must stay nullable and additive, found %q in: %s", forbidden, sqlText)
		}
	}
}
