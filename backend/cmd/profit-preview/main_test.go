//go:build unit

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const testSnapshot = `{
  "groups": [
    {"id": 1, "name": "enabled", "profit_control_enabled": true,
     "downstream_multiplier": 1, "profit_min_margin": 0.3, "profit_safety_buffer": 0}
  ],
  "accounts": [
    {"id": 1, "name": "ok", "group_ids": [1], "cost_mode": "request_charge", "upstream_cost_multiplier": "0.7"},
    {"id": 2, "name": "high", "group_ids": [1], "cost_mode": "request_charge", "upstream_cost_multiplier": "0.7001"},
    {"id": 3, "name": "null", "group_ids": [1], "cost_mode": "request_charge", "upstream_cost_multiplier": null},
    {"id": 4, "name": "contract", "group_ids": [1], "cost_mode": "contract_multiplier", "upstream_cost_multiplier": "0.5", "contract_multiplier": "0.4"}
  ]
}`

// TestRunReadsStdinAndPrintsReport covers V09-AC26: the report comes from stdin,
// the admission counts match the snapshot, and U is labelled as not the real cost.
func TestRunReadsStdinAndPrintsReport(t *testing.T) {
	var out strings.Builder
	require.NoError(t, run(nil, strings.NewReader(testSnapshot), &out))

	text := out.String()
	require.Contains(t, text, "U is the account's upstream_cost_multiplier, not its true cost")
	require.Contains(t, text, `group 1 "enabled": members=4 excluded=2 null_u=1 zero_u=0`)
	require.Contains(t, text, `contract_multiplier accounts (1): U is not the real cost of these accounts`)
	require.Contains(t, text, `account 4 "contract" U=0.5 contract=0.4`)
}

// TestRunReadsPathArgument covers V09-AC26: the snapshot can be passed as a file path.
func TestRunReadsPathArgument(t *testing.T) {
	path := filepath.Join(t.TempDir(), "snapshot.json")
	require.NoError(t, os.WriteFile(path, []byte(testSnapshot), 0o600))

	var out strings.Builder
	require.NoError(t, run([]string{path}, strings.NewReader(""), &out))
	require.Contains(t, out.String(), `group 1 "enabled": members=4 excluded=2`)
}

// TestRunRejectsBadInput checks that malformed decimals, malformed JSON and extra
// arguments fail instead of producing a report.
func TestRunRejectsBadInput(t *testing.T) {
	badDecimal := strings.Replace(testSnapshot, `"0.7"`, `"abc"`, 1)
	var out strings.Builder

	require.Error(t, run(nil, strings.NewReader(badDecimal), &out))
	require.Error(t, run(nil, strings.NewReader("{not json"), &out))
	require.Error(t, run([]string{"a.json", "b.json"}, strings.NewReader(""), &out))
	require.Error(t, run([]string{filepath.Join(t.TempDir(), "missing.json")}, strings.NewReader(""), &out))
	require.Empty(t, out.String())
}
