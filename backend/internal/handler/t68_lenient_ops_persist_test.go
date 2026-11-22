//go:build unit

package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestT68GrokMessagesRequestDiagnosticsPersistWithoutBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const path = "/v1/messages"
	const prompt = "t68-synthetic-prompt-marker"
	const key = "t68-synthetic-key-marker"
	const raw = "\xef\xbb\xbf" + `{"model":"grok-test","api_key":"` + key + `","messages":[{"role":"user","content":"` + prompt + "\t" + `"}]}`
	for _, tc := range []struct {
		name, body string
		limit      int
		status     int
	}{
		{"malformed structure is not repaired", strings.TrimSuffix(raw, "}"), len(raw) + 2, http.StatusBadRequest},
		{"normalization expansion exceeds limit", raw, len(raw) + 1, http.StatusRequestEntityTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetOpsErrorLoggerStateForTest(t)
			t.Cleanup(func() { resetOpsErrorLoggerStateForTest(t) })
			captured := make(chan *service.OpsInsertErrorLogInput, 4)
			ops := service.NewOpsService(&opsErrorLoggerRepoStub{
				insertErrorLogFn: func(_ context.Context, input *service.OpsInsertErrorLogInput) (int64, error) {
					captured <- input
					return 1, nil
				},
			}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
			h := &OpenAIGatewayHandler{
				gatewayService: &service.OpenAIGatewayService{}, billingCacheService: &service.BillingCacheService{},
				apiKeyService: &service.APIKeyService{}, concurrencyHelper: &ConcurrencyHelper{concurrencyService: service.NewConcurrencyService(nil)},
			}
			r := gin.New()
			r.Use(OpsErrorLoggerMiddleware(ops))
			r.POST(path, middleware.RequestBodyLimit(int64(tc.limit)), func(c *gin.Context) {
				c.Header("X-Request-Id", "fixture-t68-diagnostics")
				c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
					ID: 68001, Group: &service.Group{Platform: service.PlatformGrok, AllowMessagesDispatch: true},
				})
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 68002})
				h.Messages(c)
			})
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			require.Equal(t, "invalid_request_error", gjson.Get(rec.Body.String(), "error.type").String())

			require.True(t, StopOpsErrorLogWorkers())
			require.Len(t, captured, 1)
			entry := <-captured
			require.Equal(t, tc.status, entry.StatusCode)
			require.Equal(t, service.PlatformGrok, entry.Platform)
			require.Equal(t, path, entry.RequestPath)
			require.Equal(t, "fixture-t68-diagnostics", entry.RequestID)
			require.Empty(t, entry.UpstreamErrors)
			for _, got := range []string{rec.Body.String(), entry.ErrorBody, entry.ErrorMessage} {
				require.NotContains(t, got, prompt)
				require.NotContains(t, got, key)
			}
			if tc.status == http.StatusRequestEntityTooLarge {
				require.Equal(t, "too_large", gjson.Get(entry.ErrorBody, "diagnostics.kind").String())
				require.EqualValues(t, len(tc.body), gjson.Get(entry.ErrorBody, "diagnostics.content_length").Int())
				require.JSONEq(t, rec.Body.String(), gjson.Get(entry.ErrorBody, "response").Raw)
			} else {
				require.Equal(t, "Failed to parse request body", entry.ErrorMessage)
				require.JSONEq(t, rec.Body.String(), entry.ErrorBody)
			}
		})
	}
}
