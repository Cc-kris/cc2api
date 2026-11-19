//go:build unit

package admin

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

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
