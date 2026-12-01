//go:build unit

package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// budgetRetryUpstream is an in-memory upstream that returns queued responses and
// records the body of every outbound request. It never dials a socket.
type budgetRetryUpstream struct {
	responses []*http.Response
	bodies    [][]byte
}

func (u *budgetRetryUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	if req.Body == nil {
		return nil, errors.New("fixture: missing request body")
	}
	b, err := io.ReadAll(req.Body)
	_ = req.Body.Close()
	if err != nil {
		return nil, err
	}
	u.bodies = append(u.bodies, b)
	if len(u.responses) == 0 {
		return nil, errors.New("fixture: no queued response")
	}
	resp := u.responses[0]
	u.responses = u.responses[1:]
	return resp, nil
}

func (u *budgetRetryUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, concurrency)
}

func budgetRetryJSONResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestGatewayService_Forward_BudgetRetryRewritesMinimalMaxTokens(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const budgetError = `{"type":"error","error":{"type":"invalid_request_error","message":"thinking.budget_tokens must be >= 1024"}}`
	const basetenReserveError = `{"type":"error","error":{"type":"invalid_request_error","message":"Error from provider (Console Go): Upstream request failed: [invalid_request_error] must be greater than 1024 to reserve tokens for a final answer when Baseten reasoning is enabled"}}`
	basetenNearMatchError := strings.Replace(basetenReserveError, "greater than 1024", "greater than 2048", 1)
	const okReply = `{"id":"msg_budget","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":3,"output_tokens":1}}`
	// Synthetic request: max_tokens 1 with an explicit thinking budget. The retry must
	// lift max_tokens to the rectifier floor and keep the message content unchanged.
	const original = `{"model":"claude-sonnet-4-5","max_tokens":1,"stream":false,"thinking":{"type":"enabled","budget_tokens":32000},"messages":[{"role":"user","content":"hi"}]}`

	for _, tc := range []struct {
		name          string
		rectifier     string
		errorBody     string
		wantCalls     int
		wantRetryBody bool
	}{
		{name: "budget_error_with_rectifier_enabled_retries", rectifier: `{"enabled":true,"thinking_signature_enabled":true,"thinking_budget_enabled":true}`, errorBody: budgetError, wantCalls: 2, wantRetryBody: true},
		{name: "budget_error_with_budget_switch_off_does_not_retry", rectifier: `{"enabled":true,"thinking_signature_enabled":true,"thinking_budget_enabled":false}`, errorBody: budgetError, wantCalls: 1},
		{name: "baseten_exact_reserve_error_retries", rectifier: `{"enabled":true,"thinking_signature_enabled":true,"thinking_budget_enabled":true}`, errorBody: basetenReserveError, wantCalls: 2, wantRetryBody: true},
		{name: "baseten_near_match_does_not_retry", rectifier: `{"enabled":true,"thinking_signature_enabled":true,"thinking_budget_enabled":true}`, errorBody: basetenNearMatchError, wantCalls: 1},
		{name: "non_matching_error_does_not_retry", rectifier: `{"enabled":true,"thinking_signature_enabled":true,"thinking_budget_enabled":true}`, errorBody: `{"type":"error","error":{"type":"invalid_request_error","message":"reasoning quota exceeded: 1024 tokens"}}`, wantCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &budgetRetryUpstream{responses: []*http.Response{budgetRetryJSONResponse(http.StatusBadRequest, tc.errorBody)}}
			if tc.wantRetryBody {
				upstream.responses = append(upstream.responses, budgetRetryJSONResponse(http.StatusOK, okReply))
			}
			cfg := &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}
			svc := &GatewayService{
				cfg:                  cfg,
				responseHeaderFilter: compileResponseHeaderFilter(cfg),
				httpUpstream:         upstream,
				rateLimitService:     &RateLimitService{},
				deferredService:      &DeferredService{},
				settingService: NewSettingService(&settingRepoStub{values: map[string]string{
					SettingKeyRectifierSettings: tc.rectifier,
				}}, cfg),
			}
			account := &Account{
				ID:          701,
				Name:        "anthropic-apikey-budget-fixture",
				Platform:    PlatformAnthropic,
				Type:        AccountTypeAPIKey,
				Concurrency: 1,
				Credentials: map[string]any{
					"api_key":  "fixture-not-a-real-key",
					"base_url": "https://anthropic.fixture.invalid",
				},
				Extra:       map[string]any{},
				Status:      StatusActive,
				Schedulable: true,
			}
			parsed, err := ParseGatewayRequest([]byte(original), PlatformAnthropic)
			require.NoError(t, err)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

			result, err := svc.Forward(context.Background(), c, account, parsed)

			require.Len(t, upstream.bodies, tc.wantCalls)
			require.Empty(t, upstream.responses)
			require.Equal(t, int64(1), gjson.GetBytes(upstream.bodies[0], "max_tokens").Int())
			if tc.wantRetryBody {
				require.NoError(t, err)
				require.NotNil(t, result)
				require.Equal(t, http.StatusOK, rec.Code)
				require.Equal(t, "msg_budget", gjson.GetBytes(rec.Body.Bytes(), "id").String())
				retry := upstream.bodies[1]
				require.Equal(t, int64(BudgetRectifyMaxTokens), gjson.GetBytes(retry, "max_tokens").Int())
				require.Equal(t, int64(BudgetRectifyBudgetTokens), gjson.GetBytes(retry, "thinking.budget_tokens").Int())
				require.Equal(t, "enabled", gjson.GetBytes(retry, "thinking.type").String())
				require.Equal(t, "hi", gjson.GetBytes(retry, "messages.0.content").String())
				require.Equal(t, retry, parsed.Body, "successful retry must commit the exact sent body")
			} else {
				var upstreamErr *UpstreamFailoverError
				require.ErrorAs(t, err, &upstreamErr)
				require.Nil(t, result)
				require.Equal(t, http.StatusBadRequest, upstreamErr.StatusCode)
				require.False(t, c.Writer.Written())
				require.Empty(t, rec.Body.String())
				require.Equal(t, original, string(parsed.Body), "failed attempt must leave the original body unchanged")
			}
		})
	}
}
