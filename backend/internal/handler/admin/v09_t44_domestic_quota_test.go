//go:build unit

package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type t44DomesticAccountRepo struct {
	service.AccountRepository
	account *service.Account
}

func (r *t44DomesticAccountRepo) GetByID(context.Context, int64) (*service.Account, error) {
	return r.account, nil
}

func (r *t44DomesticAccountRepo) UpdateExtra(_ context.Context, _ int64, extra map[string]any) error {
	r.account.Extra = extra
	return nil
}

type t44DomesticQuotaFetcher struct {
	calls int
	snap  service.CNProviderQuotaSnapshot
}

func (f *t44DomesticQuotaFetcher) FetchQuota(context.Context, *service.Account) (*service.CNProviderQuotaSnapshot, error) {
	f.calls++
	snapshot := f.snap
	return &snapshot, nil
}

func TestV09T44DomesticQuotaUsageAndSavedAccountRows(t *testing.T) {
	gin.SetMode(gin.TestMode)
	reset := time.Date(2030, 1, 15, 0, 0, 0, 0, time.UTC)
	remaining, limit := 0.0, 100.0
	accounts := &t44DomesticAccountRepo{account: &service.Account{ID: 42, Platform: service.PlatformKimi, Type: service.AccountTypeAPIKey}}
	fetcher := &t44DomesticQuotaFetcher{snap: service.CNProviderQuotaSnapshot{
		State: "fresh", Remaining: &remaining, Limit: &limit, Unit: "CNY", ResetAt: &reset,
		Source: "https://private-upstream.invalid/fixture", Error: "fixture-internal-error",
		Tiers: []service.CNQuotaTier{{Window: "5h", UsedPercent: 80, ResetAt: &reset}, {Window: "weekly", UsedPercent: 100}},
	}}
	usage := service.NewAccountUsageService(accounts, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	usage.SetCNQuotaService(service.NewCNProviderQuotaService(accounts, fetcher))
	h := &AccountHandler{accountUsageService: usage}
	router := gin.New()
	router.GET("/api/v1/admin/accounts/:id/usage", h.GetUsage)

	var before map[string]json.RawMessage
	beforeJSON, err := json.Marshal(dto.AccountListItemFromService(accounts.account))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(beforeJSON, &before))
	require.NotContains(t, before, "cn_provider_quota_snapshot")
	require.Zero(t, fetcher.calls, "formatting the saved row must never query upstream")

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/admin/accounts/42/usage?source=active&force=true", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, 1, fetcher.calls)
	var resp struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	const wantSnapshot = `{"state":"fresh","remaining":0,"limit":100,"unit":"CNY","reset_at":"2030-01-15T00:00:00Z","tiers":[{"window":"5h","used_percent":80,"reset_at":"2030-01-15T00:00:00Z"},{"window":"weekly","used_percent":100}]}`
	require.JSONEq(t, wantSnapshot, string(resp.Data["cn_provider_quota_snapshot"]))
	for _, row := range []any{dto.AccountListItemFromService(accounts.account), dto.AccountFromService(accounts.account)} {
		encoded, err := json.Marshal(row)
		require.NoError(t, err)
		var fields map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(encoded, &fields))
		require.JSONEq(t, wantSnapshot, string(fields["cn_provider_quota_snapshot"]))
	}
	require.Equal(t, 1, fetcher.calls, "stored snapshots do not require an upstream call")
}
