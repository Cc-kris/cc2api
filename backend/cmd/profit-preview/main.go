// profit-preview reads an exported account and group snapshot and prints the
// profit-control admission report. It is offline: it opens no database, makes no
// network call and takes no credentials. Input is a JSON file path argument, or
// stdin when the argument is "-" or omitted.
//
// Decimal fields are JSON strings so that they reach shopspring/decimal exactly.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/shopspring/decimal"
)

const maxSnapshotBytes = 64 << 20

type snapshotGroup struct {
	ID                   int64   `json:"id"`
	Name                 string  `json:"name"`
	ProfitControlEnabled bool    `json:"profit_control_enabled"`
	DownstreamMultiplier float64 `json:"downstream_multiplier"`
	ProfitMinMargin      float64 `json:"profit_min_margin"`
	ProfitSafetyBuffer   float64 `json:"profit_safety_buffer"`
}

type snapshotAccount struct {
	ID                     int64   `json:"id"`
	Name                   string  `json:"name"`
	GroupIDs               []int64 `json:"group_ids"`
	CostMode               string  `json:"cost_mode"`
	UpstreamCostMultiplier *string `json:"upstream_cost_multiplier"`
	ContractMultiplier     *string `json:"contract_multiplier"`
}

type snapshot struct {
	Groups   []snapshotGroup   `json:"groups"`
	Accounts []snapshotAccount `json:"accounts"`
}

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "profit-preview:", err)
		os.Exit(1)
	}
}

func run(args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) > 1 {
		return errors.New("usage: profit-preview [snapshot.json | -]")
	}
	input := stdin
	if len(args) == 1 && args[0] != "-" {
		file, err := os.Open(args[0]) //nolint:gosec // G703: the path is the operator-supplied CLI argument, never request data
		if err != nil {
			return err
		}
		defer func() { _ = file.Close() }()
		input = file
	}

	raw, err := io.ReadAll(io.LimitReader(input, maxSnapshotBytes+1))
	if err != nil {
		return fmt.Errorf("read snapshot: %w", err)
	}
	if len(raw) > maxSnapshotBytes {
		return errors.New("snapshot exceeds 64 MiB")
	}

	var snap snapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return fmt.Errorf("decode snapshot: %w", err)
	}
	groups, accounts, err := toPreviewInputs(snap)
	if err != nil {
		return err
	}
	return writeReport(stdout, service.BuildProfitPreview(groups, accounts))
}

func toPreviewInputs(snap snapshot) ([]service.ProfitPreviewGroup, []service.ProfitPreviewAccount, error) {
	groups := make([]service.ProfitPreviewGroup, 0, len(snap.Groups))
	for _, g := range snap.Groups {
		groups = append(groups, service.ProfitPreviewGroup{
			ID:          g.ID,
			Name:        g.Name,
			Enabled:     g.ProfitControlEnabled,
			DownstreamD: g.DownstreamMultiplier,
			Margin:      g.ProfitMinMargin,
			Buffer:      g.ProfitSafetyBuffer,
		})
	}
	accounts := make([]service.ProfitPreviewAccount, 0, len(snap.Accounts))
	for _, a := range snap.Accounts {
		upstream, err := parseOptionalDecimal(a.UpstreamCostMultiplier)
		if err != nil {
			return nil, nil, fmt.Errorf("account %d upstream_cost_multiplier: %w", a.ID, err)
		}
		contract, err := parseOptionalDecimal(a.ContractMultiplier)
		if err != nil {
			return nil, nil, fmt.Errorf("account %d contract_multiplier: %w", a.ID, err)
		}
		accounts = append(accounts, service.ProfitPreviewAccount{
			ID:                 a.ID,
			Name:               a.Name,
			GroupIDs:           a.GroupIDs,
			CostMode:           a.CostMode,
			UpstreamCost:       upstream,
			ContractMultiplier: contract,
		})
	}
	return groups, accounts, nil
}

// parseOptionalDecimal keeps null as nil. Null U is an invalid cost, so the
// admission helper rejects it instead of treating it as zero.
func parseOptionalDecimal(raw *string) (*decimal.Decimal, error) {
	if raw == nil {
		return nil, nil
	}
	value, err := decimal.NewFromString(strings.TrimSpace(*raw))
	if err != nil {
		return nil, fmt.Errorf("invalid decimal %q", *raw)
	}
	return &value, nil
}

func writeReport(w io.Writer, report service.ProfitPreviewReport) error {
	fmt.Fprintln(w, "profit-preview (offline; U is the account's upstream_cost_multiplier, not its true cost)")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "per-group admission:")
	for _, g := range report.Groups {
		fmt.Fprintf(w, "  group %d %q: members=%d excluded=%d null_u=%d zero_u=%d\n",
			g.GroupID, g.GroupName, g.Members, g.Excluded, g.NullCost, g.ZeroCost)
	}
	fmt.Fprintln(w, "")
	for _, mode := range []string{"contract_multiplier", "upstream_exact", "manual"} {
		refs := report.ModeAccounts[mode]
		fmt.Fprintf(w, "%s accounts (%d): U is not the real cost of these accounts\n", mode, len(refs))
		for _, ref := range refs {
			fmt.Fprintf(w, "  account %d %q U=%s contract=%s\n",
				ref.ID, ref.Name, formatDecimal(ref.UpstreamCost), formatDecimal(ref.ContractMultiplier))
		}
	}
	return nil
}

func formatDecimal(d *decimal.Decimal) string {
	if d == nil {
		return "null"
	}
	return d.String()
}
