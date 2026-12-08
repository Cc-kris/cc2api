//go:build unit

package routes

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// These fixtures are wholly in-process: no sockets, listeners, database,
// Redis, credentials or upstream provider is involved. They exercise the
// production route registration functions (registerAccountRoutes and
// registerGrokOAuthRoutes) with synthetic repositories and accounts.
const ac84SyntheticProviderSecret = "ac84-synthetic-provider-secret-do-not-echo"

type ac84RouteAccountRepo struct {
	service.AccountRepository
	byID     map[int64]*service.Account
	list     []*service.Account
	mu       sync.Mutex
	loads    [][]int64
	byIDCall int
}

func (r *ac84RouteAccountRepo) GetByIDs(_ context.Context, ids []int64) ([]*service.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.loads = append(r.loads, append([]int64(nil), ids...))
	return r.list, nil
}

func (r *ac84RouteAccountRepo) GetByID(_ context.Context, id int64) (*service.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.byIDCall++
	account, ok := r.byID[id]
	if !ok {
		return nil, service.ErrAccountNotFound
	}
	return account, nil
}

func ac84NewUsageRouter(usageSvc *service.AccountUsageService) *gin.Engine {
	accountHandler := adminhandler.NewAccountHandler(
		nil, nil, nil, nil, nil, nil, usageSvc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	)
	router := gin.New()
	router.HandleMethodNotAllowed = true
	registerAccountRoutes(
		router.Group("/api/v1/admin"),
		&handler.Handlers{Admin: &handler.AdminHandlers{Account: accountHandler}},
		nil,
	)
	return router
}

func ac84GrokSnapshot(tier, updatedAt string, remaining int64) map[string]any {
	return map[string]any{
		"subscription_tier": tier,
		"updated_at":        updatedAt,
		"requests":          map[string]any{"limit": int64(100), "remaining": remaining},
	}
}

// TestV06AC84BatchUsageProjectionThroughRegisteredRoute confirms the batch
// usage route (V06-R14 / AC84 "批量用量") projects the canonical Grok snapshot
// through the production handler and route, ignores the stale legacy snapshot,
// deduplicates IDs, and re-projects after the account snapshot changes.
func TestV06AC84BatchUsageProjectionThroughRegisteredRoute(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		path            = "/api/v1/admin/accounts/usage/batch"
		firstAt         = "2026-11-19T12:00:00Z"
		nextAt          = "2026-11-19T12:05:00Z"
		accountID int64 = 31
	)
	account := &service.Account{
		ID:       accountID,
		Platform: service.PlatformGrok,
		Type:     service.AccountTypeOAuth,
		Extra: map[string]any{
			"grok_usage_snapshot": ac84GrokSnapshot("supergrok", firstAt, 70),
			// Legacy key carries a later timestamp but must not win while the
			// canonical snapshot is present.
			"grok_quota_snapshot": ac84GrokSnapshot("free", nextAt, 1),
		},
	}
	repo := &ac84RouteAccountRepo{list: []*service.Account{account}}
	// Only the fetch/projection dependency is wired: no probe service, token
	// provider or usage-log repository, so the request cannot leave the process.
	usageSvc := service.NewAccountUsageService(
		repo, nil, nil, nil, nil, service.NewGrokQuotaFetcher(), nil, nil, nil, nil,
	)
	router := ac84NewUsageRouter(usageSvc)

	post := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path,
			strings.NewReader(`{"account_ids":[31,31]}`)).WithContext(t.Context())
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	rec := post()
	body := rec.Body.String()
	require.Equal(t, http.StatusOK, rec.Code, body)
	require.Equal(t, "{}", gjson.Get(body, "data.errors").Raw)
	require.True(t, gjson.Get(body, "data.usage.31").Exists(), body)
	require.Equal(t, "passive", gjson.Get(body, "data.usage.31.source").String())
	require.Equal(t, "observed", gjson.Get(body, "data.usage.31.grok_quota_snapshot_state").String())
	require.Equal(t, "supergrok", gjson.Get(body, "data.usage.31.subscription_tier").String())
	require.Equal(t, firstAt, gjson.Get(body, "data.usage.31.updated_at").String())
	require.EqualValues(t, 70, gjson.Get(body, "data.usage.31.grok_request_quota.remaining").Int())
	require.NotContains(t, body, `"subscription_tier":"free"`, "stale legacy snapshot must not win")
	require.Equal(t, [][]int64{{31}}, repo.loads, "duplicate IDs must collapse to one lookup")

	account.Extra["grok_usage_snapshot"] = ac84GrokSnapshot("supergrok_heavy", nextAt, 55)
	rec = post()
	body = rec.Body.String()
	require.Equal(t, http.StatusOK, rec.Code, body)
	require.Equal(t, "supergrok_heavy", gjson.Get(body, "data.usage.31.subscription_tier").String())
	require.Equal(t, nextAt, gjson.Get(body, "data.usage.31.updated_at").String())
	require.EqualValues(t, 55, gjson.Get(body, "data.usage.31.grok_request_quota.remaining").Int())
	require.Equal(t, [][]int64{{31}, {31}}, repo.loads)
}

func ac84NewGrokResetRouter(quotaSvc *service.GrokQuotaService) *gin.Engine {
	grokHandler := adminhandler.NewGrokOAuthHandler(nil, nil, quotaSvc, nil)
	router := gin.New()
	router.HandleMethodNotAllowed = true
	registerGrokOAuthRoutes(
		router.Group("/api/v1/admin"),
		&handler.Handlers{Admin: &handler.AdminHandlers{GrokOAuth: grokHandler}},
	)
	return router
}

func ac84ResetPost(router *gin.Engine, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, target, nil))
	return rec
}

// TestV06AC84GrokQuotaResetRouteReturns501 confirms the AC84 "Reset 501"
// contract through the production Grok OAuth route registration: a configured
// Grok OAuth account always yields 501 GROK_QUOTA_RESET_UNSUPPORTED, the route
// is POST-only, and no credential material is echoed.
func TestV06AC84GrokQuotaResetRouteReturns501(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &ac84RouteAccountRepo{byID: map[int64]*service.Account{
		43: {
			ID:       43,
			Platform: service.PlatformGrok,
			Type:     service.AccountTypeOAuth,
			Credentials: map[string]any{
				"access_token":  ac84SyntheticProviderSecret,
				"refresh_token": ac84SyntheticProviderSecret,
			},
		},
		44: {ID: 44, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth},
	}}
	quotaSvc := service.NewGrokQuotaService(repo, nil, nil, nil, nil)
	router := ac84NewGrokResetRouter(quotaSvc)

	rec := ac84ResetPost(router, "/api/v1/admin/grok/accounts/43/reset-quota")
	body := rec.Body.String()
	require.Equal(t, http.StatusNotImplemented, rec.Code, body)
	require.Contains(t, body, `"reason":"GROK_QUOTA_RESET_UNSUPPORTED"`)
	require.NotContains(t, body, ac84SyntheticProviderSecret)

	// The registered route is POST-only.
	getRec := httptest.NewRecorder()
	router.ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/grok/accounts/43/reset-quota", nil).WithContext(t.Context()))
	require.Equal(t, http.StatusMethodNotAllowed, getRec.Code, getRec.Body.String())

	// Unknown and non-Grok accounts keep their own errors rather than 501.
	missing := ac84ResetPost(router, "/api/v1/admin/grok/accounts/999/reset-quota")
	require.Equal(t, http.StatusNotFound, missing.Code, missing.Body.String())
	require.Contains(t, missing.Body.String(), "GROK_QUOTA_ACCOUNT_NOT_FOUND")
	nonGrok := ac84ResetPost(router, "/api/v1/admin/grok/accounts/44/reset-quota")
	require.Equal(t, http.StatusBadRequest, nonGrok.Code, nonGrok.Body.String())
	require.Contains(t, nonGrok.Body.String(), "GROK_QUOTA_INVALID_PLATFORM")

	// A malformed path ID and a disabled quota service are rejected before the
	// quota service is consulted.
	invalidID := ac84ResetPost(router, "/api/v1/admin/grok/accounts/not-a-number/reset-quota")
	require.Equal(t, http.StatusBadRequest, invalidID.Code, invalidID.Body.String())
	disabled := ac84ResetPost(ac84NewGrokResetRouter(nil), "/api/v1/admin/grok/accounts/43/reset-quota")
	require.Equal(t, http.StatusBadRequest, disabled.Code, disabled.Body.String())
	require.NotContains(t, disabled.Body.String(), ac84SyntheticProviderSecret)

	// The successful 501 path loaded the account exactly once; the other
	// probes add one load each (missing/non-Grok) and the malformed ID none.
	require.Equal(t, 3, repo.byIDCall)
}

// TestV06AC84BatchUsageInvalidIDsAreProjectedAsErrors confirms the route
// projection keeps per-item failures while dropping them from the usage map.
func TestV06AC84BatchUsageInvalidIDsAreProjectedAsErrors(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &ac84RouteAccountRepo{}
	usageSvc := service.NewAccountUsageService(repo, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	router := ac84NewUsageRouter(usageSvc)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/usage/batch",
		strings.NewReader(`{"account_ids":[0,7]}`)).WithContext(t.Context())
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	body := rec.Body.String()
	require.Equal(t, http.StatusOK, rec.Code, body)
	require.Equal(t, [][]int64{{7}}, repo.loads)
	var failures map[string]string
	require.NoError(t, json.Unmarshal([]byte(gjson.Get(body, "data.errors").Raw), &failures))
	require.Equal(t, map[string]string{
		"0": "invalid account ID",
		"7": "account not found",
	}, failures)
	require.False(t, gjson.Get(body, "data.usage.0").Exists())
	require.False(t, gjson.Get(body, "data.usage.7").Exists())
}
