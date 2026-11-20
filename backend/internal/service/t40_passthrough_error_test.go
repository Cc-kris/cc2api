package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestV06AC116SanitizedPassthroughError(t *testing.T) {
	future := time.Now().UTC().Add(time.Hour).Format(http.TimeFormat)
	for _, tt := range []struct {
		name, retryAfter, wantRetry string
		status, wantStatus          int
	}{
		{"unauthorized", "17", "17", 401, 502},
		{"forbidden", future, future, 403, 502},
		{"bad request", "-1", "", 400, 400},
		{"overflow", "18446744073709551616", "", 429, 429},
		{"expired", "Wed, 01 Jan 2020 00:00:00 GMT", "", 400, 400},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			response := &http.Response{StatusCode: tt.status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":{"message":"private fixture detail"}}`))}
			response.Header.Set("Retry-After", tt.retryAfter)
			response.Header.Set("Set-Cookie", "private=fixture")
			response.Header.Set("WWW-Authenticate", "private fixture challenge")
			response.Header.Set("Authorization", "Bearer fixture")
			defer response.Body.Close()
			svc := &OpenAIGatewayService{}
			account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
			err := svc.handleErrorResponsePassthrough(c.Request.Context(), response, c, account, nil)
			require.Error(t, err)
			require.Equal(t, tt.wantStatus, rec.Code)
			require.Equal(t, "application/json; charset=utf-8", rec.Header().Get("Content-Type"))
			require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
			require.Equal(t, tt.wantRetry, rec.Header().Get("Retry-After"))
			for _, header := range []string{"Set-Cookie", "WWW-Authenticate", "Authorization"} {
				require.Empty(t, rec.Header().Values(header))
			}
			require.True(t, gjson.ValidBytes(rec.Body.Bytes()))
			require.Equal(t, "upstream_error", gjson.GetBytes(rec.Body.Bytes(), "error.type").String())
			require.NotContains(t, rec.Body.String(), "private fixture detail")
		})
	}
}
