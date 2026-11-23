package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type ac150NonJSONAccountRepoStub struct {
	AccountRepository
	tempUnschedIDs     []int64
	tempUnschedReasons []string
}

func (r *ac150NonJSONAccountRepoStub) SetTempUnschedulable(_ context.Context, id int64, _ time.Time, reason string) error {
	r.tempUnschedIDs = append(r.tempUnschedIDs, id)
	r.tempUnschedReasons = append(r.tempUnschedReasons, reason)
	return nil
}

// TestGatewayNonStreamingNonJSON2xxFailover verifies V06-T66 / AC150:
// non-streaming 2xx responses carrying non-JSON bodies (e.g. text/plain proxy
// pages) on both OAuth/standard and API Key passthrough paths must trigger
// unified error policy handling and return a 502 *UpstreamFailoverError with
// preserved body and headers without writing a 200 success response.
func TestGatewayNonStreamingNonJSON2xxFailover(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const rawBody = "<html>502 Bad Gateway from proxy</html>"

	for _, tc := range []struct {
		name        string
		passthrough bool
		accountType string
	}{
		{name: "oauth standard non-streaming", passthrough: false, accountType: AccountTypeOAuth},
		{name: "apikey standard non-streaming", passthrough: false, accountType: AccountTypeAPIKey},
		{name: "apikey passthrough non-streaming", passthrough: true, accountType: AccountTypeAPIKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

			resp := &http.Response{
				StatusCode: http.StatusOK,
				Header: http.Header{
					"Content-Type": {"text/plain; charset=utf-8"},
					"X-Request-Id": {"req-anth-nonjson-1"},
					"Retry-After":  {"15"},
				},
				Body: io.NopCloser(strings.NewReader(rawBody)),
			}
			account := &Account{
				ID:          15081,
				Name:        "fixture-anthropic",
				Platform:    PlatformAnthropic,
				Type:        tc.accountType,
				Status:      StatusActive,
				Schedulable: true,
				Credentials: map[string]any{
					"temp_unschedulable_enabled": true,
					"temp_unschedulable_rules": []any{
						map[string]any{
							"error_code":       float64(http.StatusBadGateway),
							"keywords":         []any{"Bad Gateway"},
							"duration_minutes": float64(5),
							"description":      "proxy 502 page",
						},
					},
				},
			}
			repo := &ac150NonJSONAccountRepoStub{}
			rl := &RateLimitService{
				accountRepo: repo,
				cfg:         &config.Config{},
			}
			svc := &GatewayService{
				cfg:              &config.Config{},
				rateLimitService: rl,
			}

			var err error
			if tc.passthrough {
				_, _, _, err = svc.handleNonStreamingResponseAnthropicAPIKeyPassthrough(c.Request.Context(), resp, c, account)
			} else {
				_, _, err = svc.handleNonStreamingResponse(c.Request.Context(), resp, c, account, "claude-sonnet-4-5", "claude-sonnet-4-5")
			}

			var failover *UpstreamFailoverError
			require.ErrorAs(t, err, &failover, "non-JSON 2xx must produce typed failover error")
			require.Equal(t, http.StatusBadGateway, failover.StatusCode)
			require.Equal(t, rawBody, string(failover.ResponseBody))
			require.Equal(t, "text/plain; charset=utf-8", failover.ResponseHeaders.Get("Content-Type"))
			require.Equal(t, "req-anth-nonjson-1", failover.ResponseHeaders.Get("X-Request-Id"))
			require.Equal(t, "15", failover.ResponseHeaders.Get("Retry-After"))
			require.False(t, c.Writer.Written(), "must not write a 200 success response before failover")
			require.Empty(t, rec.Body.String())
			require.Equal(t, []int64{account.ID}, repo.tempUnschedIDs, "unified upstream error policy must run before failover")

			rawEvents, ok := c.Get(OpsUpstreamErrorsKey)
			require.True(t, ok, "Ops upstream error event must be recorded")
			events, ok := rawEvents.([]*OpsUpstreamErrorEvent)
			require.True(t, ok)
			require.Len(t, events, 1)
			require.Equal(t, http.StatusBadGateway, events[0].UpstreamStatusCode)
			require.Equal(t, "req-anth-nonjson-1", events[0].UpstreamRequestID)
			require.Equal(t, tc.passthrough, events[0].Passthrough)
			require.Equal(t, "failover", events[0].Kind)
		})
	}
}
