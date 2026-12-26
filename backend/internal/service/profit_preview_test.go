//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestBuildProfitPreviewUsesAdmissionRule covers V09-AC26: per-group counts come
// from ProfitAdmits. With D=1, margin=0.3 and buffer=0 the threshold is 0.7, so
// U=0.7 is admitted (equality) and U=0.7001 is excluded.
func TestBuildProfitPreviewUsesAdmissionRule(t *testing.T) {
	groups := []ProfitPreviewGroup{
		{ID: 1, Name: "enabled", Enabled: true, DownstreamD: 1, Margin: 0.3, Buffer: 0},
		{ID: 2, Name: "disabled", Enabled: false, DownstreamD: 1, Margin: 0.3, Buffer: 0},
	}
	accounts := []ProfitPreviewAccount{
		{ID: 1, GroupIDs: []int64{1}, CostMode: FinanceCostModeRequestCharge, UpstreamCost: u("0.7")},
		{ID: 2, GroupIDs: []int64{1}, CostMode: FinanceCostModeRequestCharge, UpstreamCost: u("0.7001")},
		{ID: 3, GroupIDs: []int64{1}, CostMode: FinanceCostModeRequestCharge, UpstreamCost: nil},
		{ID: 4, GroupIDs: []int64{1}, CostMode: FinanceCostModeRequestCharge, UpstreamCost: u("0")},
		{ID: 5, GroupIDs: []int64{2}, CostMode: FinanceCostModeRequestCharge, UpstreamCost: u("0.9")},
		{ID: 6, GroupIDs: []int64{1, 2}, CostMode: FinanceCostModeRequestCharge, UpstreamCost: nil},
	}

	report := BuildProfitPreview(groups, accounts)

	require.Len(t, report.Groups, 2)
	enabled := report.Groups[0]
	require.Equal(t, int64(1), enabled.GroupID)
	require.Equal(t, 5, enabled.Members)
	require.Equal(t, 3, enabled.Excluded, "account 2 (U=0.7001) and null-U accounts 3 and 6 are excluded")
	require.Equal(t, 2, enabled.NullCost, "accounts 3 and 6 have null U")
	require.Equal(t, 1, enabled.ZeroCost, "account 4 has U=0, which is legal")

	disabled := report.Groups[1]
	require.Equal(t, 0, disabled.Excluded, "a group without profit control excludes nothing")
	require.Equal(t, 2, disabled.Members)
	require.Equal(t, 1, disabled.NullCost)
}

// TestBuildProfitPreviewListsCostModes covers V09-AC26: the contract, upstream_exact
// and manual lists hold only accounts of those modes, sorted by ID, and carry the
// contract multiplier beside U.
func TestBuildProfitPreviewListsCostModes(t *testing.T) {
	accounts := []ProfitPreviewAccount{
		{ID: 9, Name: "m9", CostMode: FinanceCostModeManual, UpstreamCost: u("0.5")},
		{ID: 2, Name: "c2", CostMode: FinanceCostModeContractMultiplier, UpstreamCost: u("0.4"), ContractMultiplier: u("0.3")},
		{ID: 5, Name: "x5", CostMode: profitPreviewModeUpstreamExact, UpstreamCost: u("0.6")},
		{ID: 7, Name: "r7", CostMode: FinanceCostModeRequestCharge, UpstreamCost: u("0.1")},
	}

	report := BuildProfitPreview(nil, accounts)

	contract := report.ModeAccounts[FinanceCostModeContractMultiplier]
	require.Len(t, contract, 1)
	require.Equal(t, int64(2), contract[0].ID)
	require.Equal(t, "0.3", contract[0].ContractMultiplier.String())
	require.Equal(t, "0.4", contract[0].UpstreamCost.String())

	require.Len(t, report.ModeAccounts[profitPreviewModeUpstreamExact], 1)
	require.Len(t, report.ModeAccounts[FinanceCostModeManual], 1)
	_, listed := report.ModeAccounts[FinanceCostModeRequestCharge]
	require.False(t, listed, "request_charge accounts are not listed")
}
