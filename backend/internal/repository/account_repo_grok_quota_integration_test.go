//go:build integration

package repository

import (
	"context"
	"net/http"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestGrokQuotaObservationOrderingAndAuthorization(t *testing.T) {
	for _, denial := range []string{"forbidden", "verification_required", "banned"} {
		t.Run(denial, func(t *testing.T) {
			tx := testEntTx(t)
			ctx := dbent.NewTxContext(context.Background(), tx)
			repo := newAccountRepositoryWithSQL(tx.Client(), tx, nil)
			a := mustCreateGrokCatalogAccount(t, tx.Client(), "quota-observation-"+denial)
			blockedUntil := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
			_, err := tx.ExecContext(ctx, `UPDATE accounts SET schedulable=false, temp_unschedulable_until=$2, temp_unschedulable_reason='fixture manual hold' WHERE id=$1`, a.ID, blockedUntil)
			require.NoError(t, err)
			base := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
			active := func(at time.Time, status int, entitlement, source string) bool {
				t.Helper()
				snapshot := &xai.QuotaSnapshot{StatusCode: status, EntitlementStatus: entitlement, ObservationSource: source,
					LastProbeAt: at.UTC().Format(time.RFC3339Nano), UpdatedAt: at.UTC().Format(time.RFC3339Nano)}
				ok, err := repo.RecordGrokQuotaProbeObservation(ctx, a.ID, service.GrokQuotaProbeObservation{StartedAt: at, Active: snapshot})
				require.NoError(t, err)
				return ok
			}
			billing := func(at time.Time, code int) bool {
				t.Helper()
				summary := &xai.BillingSummary{StatusCode: code, WeeklyStatusCode: code, Source: "billing_probe", UpdatedAt: at.UTC().Format(time.RFC3339Nano)}
				ok, err := repo.RecordGrokQuotaProbeObservation(ctx, a.ID, service.GrokQuotaProbeObservation{StartedAt: at, Billing: summary})
				require.NoError(t, err)
				return ok
			}
			usage := func() *service.UsageInfo {
				t.Helper()
				got, err := repo.GetByID(ctx, a.ID)
				require.NoError(t, err)
				require.False(t, got.Schedulable)
				require.NotNil(t, got.TempUnschedulableUntil)
				require.True(t, got.TempUnschedulableUntil.Equal(blockedUntil))
				return service.NewGrokQuotaFetcher().BuildUsageInfo(got)
			}
			if denial == "forbidden" {
				// Negative billing evidence can arrive out of order from another
				// replica. A newer billing-only success is not text entitlement.
				require.True(t, billing(base.Add(time.Minute), http.StatusOK))
				require.True(t, billing(base.Add(700*time.Millisecond), http.StatusForbidden))
				require.Equal(t, http.StatusOK, usage().GrokBilling.StatusCode)
			} else {
				require.True(t, active(base.Add(100*time.Millisecond), http.StatusForbidden, denial, "active_probe"))
			}
			checkDenied := func() {
				info := usage()
				require.True(t, info.IsForbidden)
				require.Equal(t, denial == "verification_required", info.NeedsVerify)
				require.Equal(t, denial == "banned", info.IsBanned)
			}
			checkDenied()
			active(base.Add(-time.Second), http.StatusOK, "", "active_probe")
			checkDenied()
			require.False(t, active(base.Add(200*time.Millisecond), http.StatusOK, "", "passive"))
			require.NoError(t, repo.UpdateExtra(ctx, a.ID, map[string]any{
				service.GrokQuotaObservationExtraKey: map[string]any{"denial": "forged"},
				service.GrokBillingSnapshotExtraKey:  map[string]any{"status_code": 200, "plan": "fixture"},
				"grok_usage_snapshot":                &xai.QuotaSnapshot{StatusCode: http.StatusOK, UpdatedAt: base.Format(time.RFC3339Nano)},
			}))
			checkDenied()
			require.True(t, active(base.Add(300*time.Millisecond), http.StatusBadGateway, "", "active_probe"))
			checkDenied()
			require.True(t, billing(base.Add(2*time.Minute), http.StatusOK))
			checkDenied()
			require.True(t, active(base.Add(400*time.Millisecond), http.StatusOK, "", "active_probe")) // same second counts
			info := usage()
			require.False(t, info.IsForbidden)
			require.False(t, info.NeedsVerify)
			require.False(t, info.IsBanned)
			require.Empty(t, info.ForbiddenType)
			// No later failed/passive/billing result should delete the active proof.
			require.True(t, active(base.Add(3*time.Minute), http.StatusBadGateway, "", "active_probe"))
			require.False(t, usage().IsForbidden)
			require.True(t, active(base.Add(4*time.Minute), http.StatusForbidden, denial, "active_probe"))
			checkDenied()
			require.False(t, active(base.Add(3*time.Minute+time.Second), http.StatusOK, "", "active_probe"))
			checkDenied()
			require.True(t, active(base.Add(5*time.Minute), http.StatusOK, "", "active_probe"))
			require.False(t, usage().IsForbidden)
		})
	}
}
