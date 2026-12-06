package migrations

import (
	"strings"
	"testing"
)

func TestCodexFingerprintModeMigration(t *testing.T) {
	content, err := FS.ReadFile("287_codex_fingerprint_mode_from_identity_mode.sql")
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	sql := strings.ToLower(string(content))

	// Verify key migration logic is present
	for _, required := range []string{
		"codex_fingerprint_mode",
		"codex_identity_mode",
		"disabled",
		"off",
		"device",
		"session",
		"full",
		"codex_fingerprint_seed",
		"gen_random_uuid",
	} {
		if !strings.Contains(sql, required) {
			t.Fatalf("codex fingerprint mode migration missing %q", required)
		}
	}

	// Verify idempotence: check that existing codex_fingerprint_mode is not overridden
	if !strings.Contains(sql, "not (extra ? 'codex_fingerprint_mode')") {
		t.Fatalf("migration must check if codex_fingerprint_mode already exists for idempotence")
	}
}
