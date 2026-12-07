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
	"time"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// TestAdminAccountUsageBatchRouteDeduplicatesAndReturnsPartialResults verifies
// that POST /api/v1/admin/accounts/usage/batch is registered, deduplicates IDs,
// makes a single repository call, and returns usage + errors for mixed success/fail.
func TestAdminAccountUsageBatchRouteDeduplicatesAndReturnsPartialResults(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const path = "/api/v1/admin/accounts/usage/batch"

	accountRepo := &batchRouteAccountRepo{
		accounts: []*service.Account{
			{ID: 1, Platform: service.PlatformOllama, Status: service.StatusActive},
			{ID: 2, Platform: service.PlatformOllama, Status: service.StatusActive},
		},
	}
	usageRepo := &batchRouteUsageRepo{
		calls: map[int64]int{},
		stats: map[int64]*usagestats.AccountStats{
			1: {Requests: 100, Tokens: 10000},
			2: {Requests: 50, Tokens: 5000},
		},
	}
	usageSvc := service.NewAccountUsageService(
		accountRepo, usageRepo, nil, nil, nil, nil, nil, nil, nil, nil,
	)
	accountHandler := adminhandler.NewAccountHandler(
		nil, nil, nil, nil, nil, nil, usageSvc, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	)

	router := gin.New()
	router.HandleMethodNotAllowed = true
	// Use the production account route registration without admin authentication.
	registerAccountRoutes(
		router.Group("/api/v1/admin"),
		&handler.Handlers{Admin: &handler.AdminHandlers{Account: accountHandler}},
		nil,
	)

	// Request with duplicates and non-existent IDs: [1, 2, 2, 7, 10, 1]
	// Expected: deduped to [1, 2, 7, 10] in first-seen order, single repo call.
	req := httptest.NewRequest(
		http.MethodPost,
		path,
		strings.NewReader(`{"account_ids":[1,2,2,7,10,1]}`),
	).WithContext(t.Context())
	req.Header.Set("Content-Type", "application/json")

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code, "response body: %s", rec.Body.String())
	wrongMethod := httptest.NewRecorder()
	router.ServeHTTP(wrongMethod, httptest.NewRequest(http.MethodGet, path, nil))
	require.Equal(t, http.StatusMethodNotAllowed, wrongMethod.Code)

	// Verify deduplication: single call with [1, 2, 7, 10].
	require.Len(t, accountRepo.loads, 1, "must deduplicate and call GetByIDs once")
	require.Equal(t, []int64{1, 2, 7, 10}, accountRepo.loads[0])

	// Verify usage stats are queried for each found account.
	require.Equal(t, map[int64]int{1: 1, 2: 1}, usageRepo.calls)

	// Parse response: usage for found accounts, errors for missing ones.
	body := rec.Body.String()
	require.True(t, gjson.Valid(body))

	require.Len(t, gjson.Get(body, "data.usage").Map(), 2)
	require.EqualValues(t, 10000, gjson.Get(body, "data.usage.1.five_hour.window_stats.tokens").Int())
	require.EqualValues(t, 5000, gjson.Get(body, "data.usage.2.five_hour.window_stats.tokens").Int())
	require.False(t, gjson.Get(body, "data.usage.7").Exists())
	require.False(t, gjson.Get(body, "data.usage.10").Exists())

	// Errors for non-existent accounts.
	var failures map[string]string
	require.NoError(t, json.Unmarshal([]byte(gjson.Get(body, "data.errors").Raw), &failures))
	require.Equal(t, map[string]string{
		"7":  "account not found",
		"10": "account not found",
	}, failures)
}

type batchRouteAccountRepo struct {
	service.AccountRepository
	accounts []*service.Account
	loads    [][]int64
}

func (r *batchRouteAccountRepo) GetByIDs(_ context.Context, ids []int64) ([]*service.Account, error) {
	r.loads = append(r.loads, append([]int64(nil), ids...))
	return r.accounts, nil
}

type batchRouteUsageRepo struct {
	service.UsageLogRepository
	mu    sync.Mutex
	calls map[int64]int
	stats map[int64]*usagestats.AccountStats
}

func (r *batchRouteUsageRepo) GetAccountWindowStats(_ context.Context, id int64, _ time.Time) (*usagestats.AccountStats, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls[id]++
	if stats, ok := r.stats[id]; ok {
		return stats, nil
	}
	return nil, nil
}
