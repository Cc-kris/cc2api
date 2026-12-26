package service

import (
	"sort"

	"github.com/shopspring/decimal"
)

// ProfitPreviewGroup is one group from an exported snapshot. DownstreamD is the
// group's rate multiplier as the caller supplies it; the preview does not apply
// user overrides or peak multipliers.
type ProfitPreviewGroup struct {
	ID          int64
	Name        string
	Enabled     bool
	DownstreamD float64
	Margin      float64
	Buffer      float64
}

// ProfitPreviewAccount is one account from an exported snapshot.
type ProfitPreviewAccount struct {
	ID                 int64
	Name               string
	GroupIDs           []int64
	CostMode           string
	UpstreamCost       *decimal.Decimal
	ContractMultiplier *decimal.Decimal
}

// ProfitPreviewGroupReport counts the accounts of one group under the admission rule.
type ProfitPreviewGroupReport struct {
	GroupID   int64
	GroupName string
	Members   int
	Excluded  int
	NullCost  int
	ZeroCost  int
}

// ProfitPreviewAccountRef is a row in the per-cost-mode account lists.
type ProfitPreviewAccountRef struct {
	ID                 int64
	Name               string
	UpstreamCost       *decimal.Decimal
	ContractMultiplier *decimal.Decimal
}

// ProfitPreviewReport is the offline profit-preview result.
type ProfitPreviewReport struct {
	Groups []ProfitPreviewGroupReport
	// ModeAccounts holds accounts whose cost_mode is contract_multiplier, upstream_exact
	// or manual, keyed by cost mode. Each list is sorted by account ID.
	ModeAccounts map[string][]ProfitPreviewAccountRef
}

// profitPreviewModeUpstreamExact is the list label the acceptance table asks for.
// No account cost mode with this exact name exists in finance_cost_mode constants,
// so the list stays empty unless a snapshot row carries this literal value.
const profitPreviewModeUpstreamExact = "upstream_exact"

// profitPreviewListedModes are the cost modes listed by profit-preview.
var profitPreviewListedModes = []string{
	FinanceCostModeContractMultiplier,
	profitPreviewModeUpstreamExact,
	FinanceCostModeManual,
}

// BuildProfitPreview evaluates every group in the snapshot with ProfitAdmits, the
// same helper the runtime scheduler uses. Groups with profit control disabled
// exclude no accounts.
func BuildProfitPreview(groups []ProfitPreviewGroup, accounts []ProfitPreviewAccount) ProfitPreviewReport {
	report := ProfitPreviewReport{ModeAccounts: make(map[string][]ProfitPreviewAccountRef)}

	for _, group := range groups {
		row := ProfitPreviewGroupReport{GroupID: group.ID, GroupName: group.Name}
		for _, account := range accounts {
			if !profitPreviewInGroup(account, group.ID) {
				continue
			}
			row.Members++
			if account.UpstreamCost == nil {
				row.NullCost++
			} else if account.UpstreamCost.IsZero() {
				row.ZeroCost++
			}
			if !group.Enabled {
				continue
			}
			if admitted, _ := ProfitAdmits(account.UpstreamCost, group.DownstreamD, group.Margin, group.Buffer); !admitted {
				row.Excluded++
			}
		}
		report.Groups = append(report.Groups, row)
	}

	for _, mode := range profitPreviewListedModes {
		report.ModeAccounts[mode] = nil
	}
	for _, account := range accounts {
		if _, listed := report.ModeAccounts[account.CostMode]; !listed {
			continue
		}
		report.ModeAccounts[account.CostMode] = append(report.ModeAccounts[account.CostMode], ProfitPreviewAccountRef{
			ID:                 account.ID,
			Name:               account.Name,
			UpstreamCost:       account.UpstreamCost,
			ContractMultiplier: account.ContractMultiplier,
		})
	}
	for _, mode := range profitPreviewListedModes {
		refs := report.ModeAccounts[mode]
		sort.Slice(refs, func(i, j int) bool { return refs[i].ID < refs[j].ID })
	}
	return report
}

func profitPreviewInGroup(account ProfitPreviewAccount, groupID int64) bool {
	for _, id := range account.GroupIDs {
		if id == groupID {
			return true
		}
	}
	return false
}
