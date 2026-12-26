package repository

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestFinanceReportRepoCoversAllFiveFXAndBonusSQLSites locks all 5 Finance report
// SQL sites required by V10-T19-BE and V10-T17 so CNY subscription FX conversion
// (pay_amount * fx_rate_to_usd) and net surcharge (amount - bonus_amount) are
// consistently applied everywhere.
func TestFinanceReportRepoCoversAllFiveFXAndBonusSQLSites(t *testing.T) {
	raw, err := os.ReadFile("finance_report_repo.go")
	require.NoError(t, err)
	src := string(raw)

	payUSDExpr := "CASE WHEN fx_rate_version_id IS NOT NULL AND fx_rate_to_usd IS NOT NULL THEN pay_amount * fx_rate_to_usd ELSE pay_amount END"
	require.GreaterOrEqual(t, strings.Count(src, payUSDExpr), 5,
		"all 5 SQL sites (Reconciliation, CashFlow summary payments, CashFlow summary surcharge, CashFlow events CTE, attachFinanceCashSummary) must convert CNY subscription pay_amount via fx_rate_to_usd")

	// Site 1: GetFinanceFunds (reconciliation / funds payment query)
	reconIdx := strings.Index(src, "func (r *financeReportRepository) GetFinanceFunds(")
	require.Positive(t, reconIdx)
	reconEnd := strings.Index(src[reconIdx+1:], "\nfunc (r *financeReportRepository)")
	reconBody := src[reconIdx : reconIdx+1+reconEnd]
	require.Contains(t, reconBody, payUSDExpr)

	// Sites 2, 3, 4: GetFinanceCashFlow (summary payments, summary surcharge, events CTE)
	cfIdx := strings.Index(src, "func (r *financeReportRepository) GetFinanceCashFlow(")
	require.Positive(t, cfIdx)
	cfEnd := strings.Index(src[cfIdx+1:], "\nfunc (r *financeReportRepository)")
	cfBody := src[cfIdx : cfIdx+1+cfEnd]
	require.GreaterOrEqual(t, strings.Count(cfBody, payUSDExpr), 3)
	require.Contains(t, cfBody, "GREATEST((")
	require.Contains(t, cfBody, "(amount-bonus_amount)")
	require.Contains(t, cfBody, "CASE WHEN fx_rate_version_id IS NOT NULL THEN 'CNY' ELSE 'USD' END")
	require.Contains(t, cfBody, "COALESCE(fx_rate_to_usd,1)::text")

	// Site 5: attachFinanceCashSummary
	attachIdx := strings.Index(src, "func (r *financeReportRepository) attachFinanceCashSummary(")
	require.Positive(t, attachIdx)
	attachBody := src[attachIdx:]
	require.Contains(t, attachBody, payUSDExpr)
}
