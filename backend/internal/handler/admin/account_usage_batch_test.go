//go:build unit

package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const batchUsageSyntheticSecret = "synthetic-provider-secret-do-not-echo"

type batchUsageHandlerAccountRepo struct {
	service.AccountRepository
	accounts []*service.Account
	mu       sync.Mutex
	loads    [][]int64
}

func (r *batchUsageHandlerAccountRepo) GetByIDs(_ context.Context, ids []int64) ([]*service.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.loads = append(r.loads, append([]int64(nil), ids...))
	return r.accounts, nil
}

type batchUsageHandlerStatsReader struct {
	service.UsageLogRepository
	mu    sync.Mutex
	calls map[int64]int
}

func (r *batchUsageHandlerStatsReader) GetAccountWindowStats(_ context.Context, id int64, _ time.Time) (*usagestats.AccountStats, error) {
	r.mu.Lock()
	r.calls[id]++
	r.mu.Unlock()
	if id == 7 {
		return nil, errors.New(batchUsageSyntheticSecret)
	}
	return &usagestats.AccountStats{Requests: 1, Tokens: id}, nil
}

func TestAccountHandlerGetBatchUsageSerializesPartialResults(t *testing.T) {
	repo := &batchUsageHandlerAccountRepo{accounts: []*service.Account{
		{ID: 1, Platform: service.PlatformOllama},
		{ID: 2, Platform: service.PlatformOllama},
		{ID: 7, Platform: service.PlatformOllama},
	}}
	reader := &batchUsageHandlerStatsReader{calls: map[int64]int{}}
	svc := service.NewAccountUsageService(repo, reader, nil, nil, nil, nil, nil, nil, nil, nil)
	h := &AccountHandler{accountUsageService: svc}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/usage/batch",
		strings.NewReader(`{"account_ids":[1,2,2,7,10,1]}`))
	h.GetBatchUsage(c)

	body := rec.Body.String()
	require.Equal(t, http.StatusOK, rec.Code, body)
	// Duplicates collapse to one repository lookup, in first-seen order.
	require.Equal(t, [][]int64{{1, 2, 7, 10}}, repo.loads)
	require.Equal(t, map[int64]int{1: 1, 2: 1, 7: 1}, reader.calls)

	require.Len(t, gjson.Get(body, "data.usage").Map(), 2)
	require.EqualValues(t, 1, gjson.Get(body, "data.usage.1.five_hour.window_stats.tokens").Int())
	require.EqualValues(t, 2, gjson.Get(body, "data.usage.2.five_hour.window_stats.tokens").Int())
	require.False(t, gjson.Get(body, "data.usage.7").Exists())

	var failures map[string]string
	require.NoError(t, json.Unmarshal([]byte(gjson.Get(body, "data.errors").Raw), &failures))
	require.Equal(t, map[string]string{
		"7":  "account usage unavailable",
		"10": "account not found",
	}, failures)
	require.NotContains(t, body, batchUsageSyntheticSecret)
}

func TestAccountHandlerGetBatchUsageValidatesBody(t *testing.T) {
	h := &AccountHandler{accountUsageService: &service.AccountUsageService{}}
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"empty list", `{"account_ids":[]}`, http.StatusOK},
		{"missing list", `{}`, http.StatusBadRequest},
		{"trailing value", `{"account_ids":[]} {}`, http.StatusBadRequest},
		{"count limit", `{"account_ids":[` + strings.Repeat("1,", service.MaxAccountUsageBatchIDs) + `1]}`, http.StatusBadRequest},
		{"body limit", `{"account_ids":[],"extra":"` + strings.Repeat("a", 8<<10) + `"}`, http.StatusRequestEntityTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/usage/batch", strings.NewReader(tc.body))
			h.GetBatchUsage(c)
			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			if tc.status == http.StatusOK {
				require.Equal(t, "{}", gjson.Get(rec.Body.String(), "data.usage").Raw)
				require.Equal(t, "{}", gjson.Get(rec.Body.String(), "data.errors").Raw)
			}
		})
	}
}
