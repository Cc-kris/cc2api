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
	"github.com/tidwall/gjson"
)

type countTokensRuntimeStateRepo struct {
	AccountRepository
	tempUnschedCalls int
	setErrorCalls    int
}

func (r *countTokensRuntimeStateRepo) SetTempUnschedulable(_ context.Context, _ int64, _ time.Time, _ string) error {
	r.tempUnschedCalls++
	return nil
}

func (r *countTokensRuntimeStateRepo) SetError(_ context.Context, _ int64, _ string) error {
	r.setErrorCalls++
	return nil
}

// OAuth accounts cannot use the platform /v1/responses/input_tokens endpoint
// (scope / proxy / endpoint availability). count_tokens must degrade to a local
// tiktoken estimate instead of surfacing an error or cooling the account.
func TestOpenAICountTokensOAuthUnsupportedStatusMatrix(t *testing.T) {
	const body = `{"model":"gpt-5.4","messages":[{"role":"user","content":"hello"}]}`
	cases := []struct {
		name       string
		statusCode int
		body       string
	}{
		{
			name:       "401_missing_responses_write_scope",
			statusCode: http.StatusUnauthorized,
			body:       `{"error":{"type":"invalid_request_error","code":"missing_scope","message":"You have insufficient permissions for this operation. Missing scopes: api.responses.write."}}`,
		},
		{
			name:       "403_missing_responses_write_scope",
			statusCode: http.StatusForbidden,
			body:       `{"error":{"type":"invalid_request_error","code":"missing_scope","message":"Missing scopes: api.responses.write"}}`,
		},
		{
			name:       "403_html_proxy_page",
			statusCode: http.StatusForbidden,
			body:       `<!doctype html><html><body>blocked</body></html>`,
		},
		{
			name:       "404_input_tokens_unsupported",
			statusCode: http.StatusNotFound,
			body:       `{"error":{"type":"invalid_request_error","message":"The /v1/responses/input_tokens endpoint was not found"}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", strings.NewReader(body))
			upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: tc.statusCode, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(tc.body))}}
			repo := &countTokensRuntimeStateRepo{}
			s := &OpenAIGatewayService{
				cfg:              &config.Config{},
				httpUpstream:     upstream,
				rateLimitService: &RateLimitService{accountRepo: repo, cfg: &config.Config{}},
			}
			a := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Credentials: map[string]any{"access_token": "synthetic"}}
			require.NoError(t, s.ForwardCountTokensAsAnthropic(context.Background(), c, a, []byte(body), ""))
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			require.Positive(t, gjson.Get(w.Body.String(), "input_tokens").Int())
			require.Len(t, upstream.requests, 1)
			// Fallback is a local capability gap: account health is untouched.
			require.Equal(t, StatusActive, a.Status)
			require.True(t, a.Schedulable)
			require.Zero(t, repo.tempUnschedCalls)
			require.Zero(t, repo.setErrorCalls)
		})
	}
}
