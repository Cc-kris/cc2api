//go:build unit

package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Exercise both handlers and the real service: a lost presence flag turns an
// explicit null into a no-op, even when the request DTO decodes correctly.
func TestGroupLimitHTTPContract(t *testing.T) {
	gin.SetMode(gin.TestMode)
	daily, weekly, monthly := 10.0, 20.0, 30.0
	repo := &grokMediaGroupRepoStub{byID: &service.Group{
		ID: 1, Name: "g", Platform: service.PlatformAnthropic, Status: service.StatusActive,
		DailyLimitUSD: &daily, WeeklyLimitUSD: &weekly, MonthlyLimitUSD: &monthly,
	}}
	svc := service.NewAdminService(nil, repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	h := NewGroupHandler(svc, nil, nil)
	r := gin.New()
	r.POST("/groups", h.Create)
	r.PUT("/groups/:id", h.Update)

	fields := []string{"daily_limit_usd", "weekly_limit_usd", "monthly_limit_usd"}
	cases := []struct {
		name, raw string
		want      any
	}{
		{"omitted", "", nil}, {"null", "null", nil}, {"negative", "-2.5", nil},
		{"zero", "0", 0.0}, {"positive", "12.5", 12.5}, {"empty string", `""`, nil},
		{"quoted zero", `"0"`, 0.0}, {"quoted positive", `" 12.5 "`, 12.5}, {"quoted negative", `"-1"`, nil},
	}
	for _, endpoint := range []struct{ method, path string }{{http.MethodPost, "/groups"}, {http.MethodPut, "/groups/1"}} {
		for i, field := range fields {
			for _, tc := range cases {
				t.Run(endpoint.method+"/"+field+"/"+tc.name, func(t *testing.T) {
					var parts []string
					want := [3]any{}
					if endpoint.method == http.MethodPost {
						parts = append(parts, `"name":"g"`, `"rate_multiplier":1`)
					} else {
						want = [3]any{10.0, 20.0, 30.0}
					}
					if tc.raw != "" {
						parts = append(parts, `"`+field+`":`+tc.raw)
						want[i] = tc.want
					}
					body := `{` + strings.Join(parts, ",") + `}`
					req := httptest.NewRequest(endpoint.method, endpoint.path, strings.NewReader(body))
					req.Header.Set("Content-Type", "application/json")
					res := httptest.NewRecorder()
					r.ServeHTTP(res, req)
					require.Equal(t, http.StatusOK, res.Code, res.Body.String())
					var result struct {
						Data map[string]any `json:"data"`
					}
					require.NoError(t, json.Unmarshal(res.Body.Bytes(), &result))
					for j, key := range fields {
						require.Contains(t, result.Data, key)
						require.Equal(t, want[j], result.Data[key], key)
					}
				})
			}
		}
	}
}

func TestGroupLimitJSONRejectsInvalidTypes(t *testing.T) {
	for _, raw := range []string{`true`, `[]`, `{}`, `"not-a-number"`, `"NaN"`, `"+Inf"`, `"-Infinity"`, `1e999`} {
		t.Run(raw, func(t *testing.T) {
			body := []byte(`{"daily_limit_usd":` + raw + `}`)
			require.Error(t, json.Unmarshal(body, &CreateGroupRequest{}))
			require.Error(t, json.Unmarshal(body, &UpdateGroupRequest{}))
		})
	}
}
