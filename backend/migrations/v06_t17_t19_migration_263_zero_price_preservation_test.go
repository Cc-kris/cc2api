package migrations

import (
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMigration263ZeroPricePredicateLogic verifies the conditional behavior of migration 263.
// This is an offline, deterministic test that checks the SQL predicate logic without a database.
//
// T17 F1 decision (owner, 2026-11-29): Option A — zero-price groups are billed at the
// default $5/1k. The predicate therefore stays 'legacy.price > 0' and zero-price groups
// keep search_price_per_1k = NULL, which the downstream billing path prices at $5/1k.
// No migration SQL change and no preflight-query change are required.
func TestMigration263ZeroPricePredicateLogic(t *testing.T) {
	// Read migration 263 source
	migration263SQL := readMigrationFileContent(t, "263_backfill_group_search_price_from_x_search_setting.sql")
	if migration263SQL == "" {
		t.Skip("migration 263 file not found; skipping SQL structure verification")
	}

	// Verify: predicate must contain the WHERE clause
	require.Contains(t, migration263SQL, "WHERE", "migration 263 must have a WHERE clause")

	// Extract the WHERE clause to understand the predicate. The clause spans
	// multiple lines, so the match must span newlines as well.
	wherePattern := regexp.MustCompile(`(?s)WHERE\s+(.*?);`)
	matches := wherePattern.FindStringSubmatch(migration263SQL)
	require.NotEmpty(t, matches, "could not extract WHERE clause from migration 263")
	wherePredicate := matches[1]

	t.Logf("Migration 263 WHERE predicate: %s", wherePredicate)

	// Test cases: (legacy_value, should_match_predicate, reason)
	testCases := []struct {
		name             string
		legacyValue      string
		predicateMatches bool
		reason           string
	}{
		{
			name:             "positive_price_should_match",
			legacyValue:      "5.00",
			predicateMatches: true,
			reason:           "5.00 > 0 is true; should backfill",
		},
		{
			name:             "zero_price_does_not_match_current_predicate",
			legacyValue:      "0",
			predicateMatches: false,
			reason:           "0 > 0 is false; current predicate skips it, leaves NULL",
		},
		{
			name:             "zero_int_does_not_match_current_predicate",
			legacyValue:      "0.00",
			predicateMatches: false,
			reason:           "0.00 > 0 is false; current predicate skips it",
		},
		{
			name:             "negative_does_not_match",
			legacyValue:      "-5",
			predicateMatches: false,
			reason:           "-5 > 0 is false; and would fail numeric regex anyway",
		},
		{
			name:             "malformed_does_not_match",
			legacyValue:      "not_a_number",
			predicateMatches: false,
			reason:           "fails regex; CTE CASE returns NULL; NULL > 0 is false",
		},
		{
			name:             "decimal_should_match",
			legacyValue:      "2.50",
			predicateMatches: true,
			reason:           "2.50 > 0 is true; should backfill to 2500",
		},
		{
			// The migration regex allows at most 10 integer digits, so 999999999
			// is the largest in-range integer: 999999999 * 1000 = 999999999000.
			name:             "large_number_in_range_should_match",
			legacyValue:      "999999999",
			predicateMatches: true,
			reason:           "999999999000 < 1000000000000 and > 0; should backfill",
		},
		{
			// 1000000000 * 1000 equals the ceiling exactly, and the predicate is '<'.
			name:             "large_number_out_of_range_does_not_match",
			legacyValue:      "1000000000",
			predicateMatches: false,
			reason:           "1000000000000 equals the ceiling; predicate rejects it",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Parse legacy value exactly as the migration CTE does: the numeric
			// regex gates the cast, and a non-match yields a NULL price.
			numMatches := numeric.FindStringSubmatch(tc.legacyValue)

			// Apply the migration predicate to the parsed value:
			// legacy.price > 0 AND legacy.price < 1000000000000, where the price
			// is the legacy value multiplied by 1000. PostgreSQL evaluates this in
			// exact numeric, so the test uses big.Rat rather than float64 to avoid
			// rounding at the 1e12 ceiling.
			var predicateResult bool
			if numMatches != nil {
				raw, ok := new(big.Rat).SetString(strings.TrimSpace(tc.legacyValue))
				require.Truef(t, ok, "parse legacy value %q as rational", tc.legacyValue)
				price := new(big.Rat).Mul(raw, big.NewRat(1000, 1))
				predicateResult = price.Sign() > 0 && price.Cmp(big.NewRat(1000000000000, 1)) < 0
			}

			assert.Equal(t, tc.predicateMatches, predicateResult,
				"legacy_value=%s: %s", tc.legacyValue, tc.reason)
		})
	}

	// T17 F1 = Option A (decided by the owner on 2026-11-29). The shipped predicate must
	// remain 'legacy.price > 0': zero-price groups are not backfilled, they stay NULL,
	// and the downstream billing path charges the $5/1k default. This is asserted rather
	// than merely logged so a future predicate change cannot land silently.
	currentPredicateUsesGreaterThan := regexp.MustCompile(`legacy\.price\s*>\s*0`).MatchString(wherePredicate)
	require.True(t, currentPredicateUsesGreaterThan,
		"T17 F1 is Option A: migration 263 must keep the 'legacy.price > 0' predicate "+
			"(zero-price groups stay NULL → $5/1k default). Changing to '>= 0' would reverse the owner decision")
	t.Logf("T17 F1 Option A confirmed: zero-price groups stay NULL → $5/1k default billing")
}

// numeric is the same regex used in migration 263's CTE
var numeric = regexp.MustCompile(`^(0|[1-9][0-9]{0,9})(\.[0-9]{1,10})?$`)

// readMigrationFileContent reads a migration SQL file from the standard location.
// Tests run with the package directory (backend/migrations) as cwd, so the path is
// resolved from the test source location instead of a "./migrations/" prefix.
func readMigrationFileContent(t *testing.T, filename string) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	require.True(t, ok, "runtime.Caller failed to report the test source path")
	path := filepath.Join(filepath.Dir(thisFile), filename)
	content, err := os.ReadFile(path)
	if err != nil {
		t.Logf("Note: could not read migration file %s: %v", filename, err)
		return ""
	}
	return string(content)
}

// TestMigration263F1DecisionRecord pins the settled T17 F1 decision so the record
// lives with the code, not only in the acceptance notes.
//
// T17 F1 = Option A (owner, 2026-11-29): zero-price Grok groups are billed at the
// default $5/1k. Option B (keep them free) was not chosen, so the migration predicate
// stays '> 0' and the T17 preflight COUNT predicate stays '> 0'.
func TestMigration263F1DecisionRecord(t *testing.T) {
	t.Run("Option_A_Selected_Default_Billing", func(t *testing.T) {
		// migration 263 predicate: WHERE legacy.price > 0
		// Result: zero-price groups have search_price_per_1k = NULL
		// Billing consequence: NULL → $5/1k default
		// Requires: release notes; no code change
		t.Logf("T17 F1: Option A selected — zero-price groups bill at the $5/1k default")
		t.Logf("  - Zero-price groups: search_price_per_1k = NULL → $5/1k default")
		t.Logf("  - Migration 263 predicate: unchanged ('legacy.price > 0')")
		t.Logf("  - T17 preflight COUNT predicate: unchanged ('legacy.price > 0')")
	})

	t.Run("Option_B_Not_Selected", func(t *testing.T) {
		// Would require: WHERE legacy.price >= 0 so zero-price groups are backfilled to 0
		// and bill as free (v0.3.17 behavior). Rejected by the owner on 2026-11-29.
		t.Logf("T17 F1: Option B not selected — no predicate change to '>= 0'")
	})
}
