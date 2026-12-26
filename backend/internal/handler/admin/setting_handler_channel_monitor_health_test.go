//go:build unit

package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestSettingChannelMonitorHealthMinimumSample(t *testing.T) {
	const key = service.SettingKeyChannelMonitorHealthMinimumSample
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{})
	check := func(rec *httptest.ResponseRecorder, want int) {
		t.Helper()
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, strconv.Itoa(want), gjson.GetBytes(rec.Body.Bytes(), "data."+key).Raw)
	}
	get := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/admin/settings", nil)
		h.GetSettings(c)
		return rec
	}
	check(get(), 10)
	audit := captureAuditLog(t)
	for _, v := range []int{1, 1000, 20} {
		audit.Reset()
		check(doUpdateSettings(t, h, map[string]any{key: v}, nil), v)
		require.Contains(t, audit.String(), key)
		require.Equal(t, strconv.Itoa(v), repo.values[key])
		check(get(), v)
	}
	audit.Reset()
	check(doUpdateSettings(t, h, map[string]any{"site_name": "unchanged threshold"}, nil), 20)
	require.NotContains(t, repo.lastUpdates, key)
	require.NotContains(t, audit.String(), key)
	for _, v := range []any{0, -1, 1001, 1.5, json.RawMessage(`10.0`), "20", nil, true, []int{10}, map[string]int{"n": 10}} {
		rec := doUpdateSettings(t, h, map[string]any{key: v, "site_name": "must not save"}, nil)
		require.Equal(t, http.StatusBadRequest, rec.Code, "input: %v", v)
		require.Equal(t, "20", repo.values[key])
		require.Equal(t, "unchanged threshold", repo.values[service.SettingKeySiteName])
	}
}
