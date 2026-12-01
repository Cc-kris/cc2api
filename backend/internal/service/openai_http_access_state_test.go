package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type openAIHTTPAccessStateRepo struct {
	AccountRepository
	ids      []int64
	messages []string
}

func (r *openAIHTTPAccessStateRepo) SetError(_ context.Context, id int64, message string) error {
	r.ids = append(r.ids, id)
	r.messages = append(r.messages, message)
	return nil
}

func TestOpenAIForwardHTTPAccessState(t *testing.T) {
	const structured = `{"error":{"code":"organization_deactivated","message":"echo fixture-private-value"}}`
	for _, mode := range []struct {
		name              string
		passthrough, pool bool
	}{
		{"standard", false, false},
		{"passthrough", true, false},
		{"standard_pool", false, true},
		{"passthrough_pool", true, true},
	} {
		t.Run(mode.name, func(t *testing.T) {
			for _, tc := range []struct {
				name, body      string
				status          int
				committed, mark bool
			}{
				{"structured", structured, http.StatusBadRequest, false, true},
				{"structured_502", structured, http.StatusBadGateway, false, true},
				{"free_form", `{"error":{"type":"invalid_request_error","code":"unknown_parameter","message":"Unknown parameter: account disabled"}}`, http.StatusBadRequest, false, false},
				{"echoed_object", `{"error":{"type":"invalid_request_error","code":"unknown_parameter"},"echo":{"code":"organization_deactivated"}}`, http.StatusBadRequest, false, false},
				{"context_window", `{"error":{"code":"context_length_exceeded","message":"input exceeds the context window"},"detail":{"code":"workspace_suspended"}}`, http.StatusBadRequest, false, false},
				{"policy", `{"error":{"code":"content_policy_violation"},"detail":{"code":"workspace_suspended"}}`, http.StatusBadRequest, false, false},
				{"committed", structured, http.StatusBadRequest, true, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					upstream := &httpUpstreamRecorder{resp: &http.Response{
						StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body)),
						Header: http.Header{"Content-Type": {"application/json"}},
					}}
					repo := &openAIHTTPAccessStateRepo{}
					svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, rateLimitService: &RateLimitService{accountRepo: repo}}
					account := &Account{ID: 940, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true,
						Credentials: map[string]any{"access_token": "synthetic-token"}, Extra: map[string]any{"openai_passthrough": mode.passthrough}}
					if mode.pool {
						account.Type = AccountTypeAPIKey
						account.Credentials = map[string]any{"api_key": "synthetic-key", "pool_mode": true, "pool_mode_retry_status_codes": []any{float64(tc.status)}}
						require.True(t, account.IsPoolModeRetryableStatus(tc.status))
					}
					require.Equal(t, mode.passthrough, account.IsOpenAIPassthroughEnabled())
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
					if tc.committed {
						c.Data(http.StatusAccepted, "text/plain", []byte("already delivered"))
					}
					result, err := svc.Forward(c.Request.Context(), c, account, []byte(`{"model":"gpt-5","input":"hi"}`))
					require.Nil(t, result)
					require.Error(t, err)
					require.Len(t, upstream.requests, 1)
					var failover *UpstreamFailoverError
					if !tc.mark {
						require.NotErrorAs(t, err, &failover)
						require.Empty(t, repo.ids)
						if tc.committed {
							require.Equal(t, http.StatusAccepted, rec.Code)
							require.Equal(t, "already delivered", rec.Body.String())
						}
						return
					}
					require.ErrorAs(t, err, &failover)
					require.Equal(t, tc.status, failover.StatusCode)
					require.False(t, failover.RetryableOnSameAccount)
					require.False(t, failover.SafeToFailoverAfterWrite)
					require.False(t, c.Writer.Written())
					require.NotContains(t, string(failover.ResponseBody), "fixture-private-value")
					require.Equal(t, []int64{account.ID}, repo.ids)
					require.Equal(t, []string{"OpenAI upstream account or workspace is unavailable"}, repo.messages)
					_, _, eligible := classifyOpenAIAPIKeyHealthFailure(err)
					require.False(t, eligible, "explicitly disabled accounts do not enter the rolling failure counter")
				})
			}
		})
	}
}
