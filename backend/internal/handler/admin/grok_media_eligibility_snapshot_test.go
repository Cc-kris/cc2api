//go:build unit

package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// grokMediaSnapshotRepo is a synthetic account repository. Only the methods on
// the real read path are implemented. Calls to any other method panic through
// the nil embedded interface, so an unexpected write path fails loudly.
type grokMediaSnapshotRepo struct {
	service.AccountRepository
	account *service.Account
	writes  int
}

func (r *grokMediaSnapshotRepo) GetByID(_ context.Context, id int64) (*service.Account, error) {
	if r.account == nil || r.account.ID != id {
		return nil, service.ErrAccountNotFound
	}
	return r.account, nil
}

func (r *grokMediaSnapshotRepo) UpdateGrokMediaEligibilityOverride(_ context.Context, _ int64, _ *bool) (bool, error) {
	r.writes++
	return true, nil
}

func grokMediaSnapshotOAuthAccount(billing *xai.BillingSummary) *service.Account {
	account := &service.Account{
		ID: 31, Name: "grok-oauth", Platform: service.PlatformGrok, Type: service.AccountTypeOAuth,
		Status: service.StatusActive, Schedulable: true,
		Extra: map[string]any{"unrelated": "kept"},
	}
	if billing != nil {
		account.Extra[service.GrokBillingSnapshotExtraKey] = billing
	}
	account.PrepareSharedSnapshot()
	return account
}

func TestGrokMediaEligibilityReadHandlerSnapshotDistinctions(t *testing.T) {
	usage := 12.0
	cases := []struct {
		name       string
		billing    *xai.BillingSummary
		wantEligib string
		reason     string
	}{
		{name: "none snapshot is unobserved", billing: nil, wantEligib: "false", reason: "billing_unobserved"},
		{
			name:       "partial with one failed window and usage is eligible",
			billing:    &xai.BillingSummary{StatusCode: http.StatusOK, Partial: true, FailedWindows: []string{"monthly"}, UsagePercent: &usage, PeriodType: "weekly"},
			wantEligib: "true", reason: "eligible",
		},
		{
			name:       "partial with two failed windows is inconclusive",
			billing:    &xai.BillingSummary{StatusCode: http.StatusOK, Partial: true, FailedWindows: []string{"weekly", "monthly"}, UsagePercent: &usage},
			wantEligib: "false", reason: "billing_inconclusive",
		},
		{
			name:       "weekly usage percent is paid evidence",
			billing:    &xai.BillingSummary{StatusCode: http.StatusOK, PeriodType: "weekly", UsagePercent: &usage},
			wantEligib: "true", reason: "eligible",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			account := grokMediaSnapshotOAuthAccount(tc.billing)
			repo := &grokMediaSnapshotRepo{account: account}
			handler := &AccountHandler{adminService: service.NewAdminService(nil, nil, repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)}
			router := gin.New()
			router.GET("/accounts/:id/grok-media-eligibility", handler.GetGrokMediaEligibility)

			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/accounts/31/grok-media-eligibility", nil))

			require.Equal(t, http.StatusOK, recorder.Code)
			require.Contains(t, recorder.Body.String(), `"eligible":`+tc.wantEligib)
			require.Contains(t, recorder.Body.String(), `"reason":"`+tc.reason+`"`)
			require.Equal(t, "kept", account.Extra["unrelated"], "read must not alter unrelated extra")
			require.Zero(t, repo.writes, "read path must not write")
		})
	}
}
