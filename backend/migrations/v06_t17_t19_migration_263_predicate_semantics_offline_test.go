package migrations

// Offline semantic pin for migration 263 (T17/T19).
//
// This file does NOT execute SQL and does NOT touch a database. It reads the
// literal migration text from disk, asserts that the live predicate is still
// `legacy.price > 0` (plus the `< 1000000000000` ceiling and the rerun guard),
// re-derives the value transform from the guard regex found in the SQL, and
// evaluates the resulting predicate in Go over representative inputs.
//
// Why a Go model is truthful here: the CTE's CASE only casts `btrim(value)`
// after the guard regex matches, and every string the regex accepts is a plain
// decimal literal (<=10 integer digits, <=10 fraction digits) that PostgreSQL's
// numeric cast always accepts. A regex miss yields NULL, and `NULL > 0` inside
// a WHERE clause is UNKNOWN, which never passes. Malformed/unparseable values
// are therefore excluded by exactly two mechanisms Go can reproduce: the guard
// regex and three-valued logic. Precision is arbitrary on both sides (PG
// numeric, Go big.Rat), including the `* 1000` step.
//
// F1 (should zero-price groups stay free?) is an OPEN owner decision. This test
// records the CURRENT SQL behaviour; it neither endorses nor changes it. If the
// predicate (or the guard regex) changes, these assertions fail so the change
// must be made deliberately and the decision recorded.

import (
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const mig263File = "263_backfill_group_search_price_from_x_search_setting.sql"

// mig263ReadSQL locates migration 263 relative to this test's own source file,
// so it works regardless of the test process working directory.
func mig263ReadSQL(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	require.True(t, ok, "runtime.Caller failed to report the test source path")
	path := filepath.Join(filepath.Dir(thisFile), mig263File)
	body, err := os.ReadFile(path)
	require.NoErrorf(t, err, "read migration 263 next to test source: %s", path)
	return string(body)
}

// mig263StripComments removes `--` line comments so structural assertions never
// match documentation prose.
func mig263StripComments(sql string) string {
	var b strings.Builder
	for _, line := range strings.Split(sql, "\n") {
		if i := strings.Index(line, "--"); i >= 0 {
			line = line[:i]
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String()
}

// mig263Squash collapses all whitespace runs to single spaces for exact,
// newline-independent comparisons.
func mig263Squash(sql string) string {
	return strings.Join(strings.Fields(sql), " ")
}

func TestMigration263CurrentPredicateIsPinned_20261129(t *testing.T) {
	sql := mig263Squash(mig263StripComments(mig263ReadSQL(t)))

	// Current predicate. F1 is OPEN: this pins behaviour, it does not bless it.
	require.Contains(t, sql, "WHERE legacy.price > 0",
		"current migration 263 must select only strictly positive prices")
	require.Contains(t, sql, "legacy.price < 1000000000000",
		"current migration 263 must keep the upper ceiling")
	require.Contains(t, sql, "g.search_price_per_1k IS NULL",
		"rerun guard must remain so backfill is a one-time no-op")

	// Exactly two comparisons on legacy.price, in order: `> 0` then `< 1e12`.
	ops := regexp.MustCompile(`legacy\.price\s*(>=|<=|<>|!=|>|<|=)\s*([0-9]+)`).
		FindAllStringSubmatch(sql, -1)
	require.Len(t, ops, 2, "expected exactly two legacy.price comparisons in migration 263")
	require.Equal(t, []string{">", "0"}, ops[0][1:], "zero-price gate must stay `> 0`")
	require.Equal(t, []string{"<", "1000000000000"}, ops[1][1:], "ceiling must stay `< 1e12`")

	// A `>= 0` switch is the F1 alternative; if it ever lands, this test must be
	// updated together with the owner decision, not silently.
	require.NotContains(t, sql, "legacy.price >= 0",
		"predicate changed to `>= 0`; update this pin only with an explicit F1 decision")
}

// mig263Cmp is one comparison on legacy.price, parsed from the SQL itself so
// the model cannot drift from the file it claims to describe.
type mig263Cmp struct {
	op    string
	bound *big.Rat
}

func (c mig263Cmp) holds(x *big.Rat) bool {
	switch c.op {
	case ">":
		return x.Cmp(c.bound) > 0
	case ">=":
		return x.Cmp(c.bound) >= 0
	case "<":
		return x.Cmp(c.bound) < 0
	case "<=":
		return x.Cmp(c.bound) <= 0
	case "=":
		return x.Cmp(c.bound) == 0
	case "<>", "!=":
		return x.Cmp(c.bound) != 0
	}
	panic("unsupported comparison operator in migration 263: " + c.op)
}

// mig263ParsePredicate extracts the legacy.price comparisons from the SQL.
func mig263ParsePredicate(t *testing.T, sql string) []mig263Cmp {
	t.Helper()
	matches := regexp.MustCompile(`legacy\.price\s*(>=|<=|<>|!=|>|<|=)\s*([0-9]+)`).
		FindAllStringSubmatch(sql, -1)
	require.Len(t, matches, 2, "expected exactly two legacy.price comparisons in migration 263")
	out := make([]mig263Cmp, 0, len(matches))
	for _, m := range matches {
		bound, ok := new(big.Rat).SetString(m[2])
		require.Truef(t, ok, "bad predicate bound in migration 263: %q", m[2])
		out = append(out, mig263Cmp{op: m[1], bound: bound})
	}
	return out
}

// mig263Describe renders the parsed predicate for failure messages.
func mig263Describe(cmps []mig263Cmp) string {
	parts := make([]string, len(cmps))
	for i, c := range cmps {
		parts[i] = "legacy.price " + c.op + " " + c.bound.RatString()
	}
	return strings.Join(parts, " AND ")
}

// mig263Model reproduces the CTE + WHERE semantics in Go, using the predicate
// comparisons parsed from the SQL:
//
//	price = CASE WHEN btrim(value) ~ guard THEN btrim(value)::numeric * 1000 END
//	selected = every parsed comparison holds on price
//
// A guard miss models the CASE's NULL (price == nil); NULL comparisons are
// UNKNOWN and never select, so selected is false.
func mig263Model(guard *regexp.Regexp, cmps []mig263Cmp, value string) (selected bool, price *big.Rat) {
	trimmed := strings.Trim(value, " ") // btrim() with no char set strips spaces only
	if !guard.MatchString(trimmed) {
		return false, nil
	}
	raw, ok := new(big.Rat).SetString(trimmed)
	if !ok {
		// Unreachable for this guard, which only admits plain decimal literals.
		panic("migration 263 guard matched a non-numeric literal: " + trimmed)
	}
	p := new(big.Rat).Mul(raw, big.NewRat(1000, 1))
	for _, c := range cmps {
		if !c.holds(p) {
			return false, p
		}
	}
	return true, p
}

func TestMigration263LegacyPricePredicateSemanticsOffline_20261129(t *testing.T) {
	sql := mig263Squash(mig263StripComments(mig263ReadSQL(t)))

	// Re-derive the guard regex from the SQL so a regex edit cannot silently
	// change the model below: the literal is asserted exactly, then compiled.
	guards := regexp.MustCompile(`btrim\(value\)\s*~\s*'([^']+)'`).FindAllStringSubmatch(sql, -1)
	require.Len(t, guards, 1, "expected exactly one btrim(value) ~ '...' guard in migration 263")
	require.Equal(t, `^(0|[1-9][0-9]{0,9})(\.[0-9]{1,10})?$`, guards[0][1],
		"guard regex drifted; update the model deliberately")
	guard, err := regexp.Compile(guards[0][1])
	require.NoError(t, err)

	// The predicate itself is parsed from the SQL, so switching `> 0` to `>= 0`
	// (or any other operator) changes the model and fails the zero cases below.
	cmps := mig263ParsePredicate(t, sql)

	cases := []struct {
		name      string
		category  string
		value     string
		wantMatch bool
		wantPrice string // decimal string; "" means the model must yield NULL
		note      string
	}{
		{"positive_decimal", "positive", "5.00", true, "5000", "5.00*1000=5000 > 0"},
		{"positive_small", "positive", "0.001", true, "1", "0.001*1000=1 > 0"},
		{"positive_padded", "positive", " 2.5 ", true, "2500", "btrim strips spaces, then *1000"},
		{"positive_upper_inrange", "positive", "999999999", true, "999999999000", "largest integer strictly under the 1e12 ceiling after *1000"},
		{"zero", "zero", "0", false, "0", "0 > 0 is false; F1 open — currently excluded"},
		{"zero_decimal", "zero", "0.00", false, "0", "0.00*1000=0; still excluded"},
		{"negative", "negative", "-5", false, "", "guard rejects leading '-' -> CASE NULL -> UNKNOWN -> excluded"},
		{"malformed_text", "malformed", "not_a_number", false, "", "guard miss -> NULL -> excluded"},
		{"malformed_empty", "malformed", "", false, "", "empty string -> guard miss -> NULL"},
		{"malformed_leading_zero", "malformed", "05", false, "", "guard rejects leading zero"},
		{"malformed_trailing_dot", "malformed", "1.", false, "", "guard requires fraction digits after '.'"},
		{"malformed_leading_dot", "malformed", ".5", false, "", "guard requires an integer part"},
		{"malformed_exponent", "malformed", "1e5", false, "", "guard rejects exponents even though numeric accepts them"},
		{"malformed_separator", "malformed", "1,000", false, "", "thousands separator rejected"},
		{"malformed_nan", "malformed", "NaN", false, "", "guard rejects NaN even though numeric accepts it"},
		{"boundary_ceiling", "boundary", "1000000000", false, "1000000000000", "*1000 equals the ceiling; '<' excludes"},
		{"boundary_under_ceiling", "boundary", "999999999.9999999999", true, "999999999999.9999999", "just under the ceiling"},
	}

	predicateText := mig263Describe(cmps)
	for _, tc := range cases {
		t.Run(tc.category+"/"+tc.name, func(t *testing.T) {
			got, price := mig263Model(guard, cmps, tc.value)
			require.Equalf(t, tc.wantMatch, got,
				"value %q: predicate %q should match=%v (%s)",
				tc.value, predicateText, tc.wantMatch, tc.note)

			if tc.wantPrice == "" {
				require.Nilf(t, price, "value %q must model CASE NULL", tc.value)
				return
			}
			require.NotNilf(t, price, "value %q: expected price %s, got NULL", tc.value, tc.wantPrice)
			want, ok := new(big.Rat).SetString(tc.wantPrice)
			require.Truef(t, ok, "bad expected price in test table: %q", tc.wantPrice)
			require.Zerof(t, price.Cmp(want), "value %q -> price %s, want %s",
				tc.value, price.RatString(), tc.wantPrice)
		})
	}
}
