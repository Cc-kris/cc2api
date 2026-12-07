package migrations

import (
	"os"
	"strings"
	"testing"
)

func TestOpsMetricsTTFTSampleCountMigration308(t *testing.T) {
	raw, err := os.ReadFile("308_ops_metrics_ttft_sample_count.sql")
	if err != nil {
		t.Fatalf("read 308 migration: %v", err)
	}
	sqlText := strings.TrimSpace(string(raw))
	upper := strings.ToUpper(sqlText)

	for _, required := range []string{
		"SET LOCAL lock_timeout = '5s';",
		"SET LOCAL statement_timeout = '10min';",
		"ALTER TABLE ops_metrics_hourly",
		"ALTER TABLE ops_metrics_daily",
		"ADD COLUMN IF NOT EXISTS ttft_sample_count BIGINT NOT NULL DEFAULT 0;",
	} {
		if !strings.Contains(sqlText, required) {
			t.Fatalf("308 migration missing %q in:\n%s", required, sqlText)
		}
	}

	if strings.Count(sqlText, "ADD COLUMN IF NOT EXISTS ttft_sample_count BIGINT NOT NULL DEFAULT 0;") != 2 {
		t.Fatalf("308 migration must add ttft_sample_count to both hourly and daily tables:\n%s", sqlText)
	}

	for _, forbidden := range []string{"CONCURRENTLY", "DROP ", "CREATE TABLE", "TRUNCATE "} {
		if strings.Contains(upper, forbidden) {
			t.Fatalf("308 migration must be a plain transactional additive migration, found %q", forbidden)
		}
	}
}
