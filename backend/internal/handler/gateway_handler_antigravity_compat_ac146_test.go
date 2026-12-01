package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestV06AC146AntigravityCompatHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		path, input, textPath, errorPath string
		handle                           func(*GatewayHandler, *gin.Context)
	}{
		{"/v1/chat/completions", `"messages":[{"role":"user","content":"hello"}]`, "choices.0.message.content", "error.type", (*GatewayHandler).ChatCompletions},
		{"/v1/responses", `"input":"hello"`, "output.0.content.0.text", "error.code", (*GatewayHandler).Responses},
	} {
		t.Run(tc.path, func(t *testing.T) {
			serve := func(h *GatewayHandler, key *service.APIKey, body string) *httptest.ResponseRecorder {
				w := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(w)
				req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				ctx := context.WithValue(req.Context(), ctxkey.Group, key.Group)
				c.Request = req.WithContext(context.WithValue(ctx, ctxkey.RequestID, "ac146-client-request"))
				c.Set(string(middleware.ContextKeyAPIKey), key)
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: key.UserID, Concurrency: 10})
				tc.handle(h, c)
				return w
			}
			t.Run("missing model is local", func(t *testing.T) {
				group := &service.Group{ID: 1, Platform: service.PlatformAntigravity}
				key := &service.APIKey{ID: 2, UserID: 3, GroupID: &group.ID, Group: group}
				// No gateway or token provider is installed: validation must return before dispatch.
				w := serve(&GatewayHandler{}, key, "{"+tc.input+"}")
				require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
				require.Equal(t, "invalid_request_error", gjson.Get(w.Body.String(), tc.errorPath).String())
				require.Equal(t, "model is required", gjson.Get(w.Body.String(), "error.message").String())
			})
			t.Run("unary usage-only attempt is not a success", func(t *testing.T) {
				const model = "gemini-3.1-pro-high"
				const usageOnly = `data: {"response":{"responseId":"usage-only-fixture","usageMetadata":{"promptTokenCount":900}}}` + "\n\n"
				const completed = `data: {"response":{"responseId":"completed-fixture","candidates":[{"content":{"parts":[{"text":"fixture answer"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":3}}}` + "\n\n"
				account := newStreamBillingAccount(1461, 0, 1)
				account.Platform, account.Type = service.PlatformAntigravity, service.AccountTypeOAuth
				account.Credentials = map[string]any{
					"access_token":  "synthetic-ac146-access-token",
					"project_id":    "fixture-project",
					"model_mapping": map[string]any{model: model},
				}
				h := newStreamBillingHarness(t, false, []*service.Account{account}, map[int64][]streamBillingUpstreamStep{
					account.ID: {{body: usageOnly}, {body: completed}},
				})
				t.Cleanup(h.cleanup)
				h.group.Platform = service.PlatformAntigravity
				// Static synthetic token only: no OAuth service, token refresh, or project lookup.
				provider := service.NewAntigravityTokenProvider(nil, nil, nil)
				upstream := &ac146AntigravityUpstream{streamBillingUpstream: h.upstream}
				settings := service.NewSettingService(nil, nil)
				h.handler.antigravityGatewayService = service.NewAntigravityGatewayService(nil, nil, nil, provider, nil, upstream, settings, nil)

				w := serve(h.handler, h.apiKey, `{"model":"`+model+`","stream":false,`+tc.input+`}`)
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				require.True(t, gjson.Valid(w.Body.String()), "only one complete JSON response should be written")
				require.Equal(t, "fixture answer", gjson.Get(w.Body.String(), tc.textPath).String())
				require.NotContains(t, w.Body.String(), "usage-only-fixture")
				require.Equal(t, []string{"/v1internal:streamGenerateContent", "/v1internal:streamGenerateContent"}, upstream.paths)
				require.Equal(t, 2, h.upstream.callCount(account.ID))
				logs := h.usage.snapshot()
				require.Len(t, logs, 1)
				require.Equal(t, account.ID, logs[0].AccountID)
				require.Equal(t, 8, logs[0].InputTokens)
				require.Equal(t, 3, logs[0].OutputTokens)
				_, billingCalls := h.billing.snapshot()
				require.Equal(t, 1, billingCalls)
			})
			t.Run("streaming usage-only attempt fails over before commit", func(t *testing.T) {
				const model = "gemini-3.1-pro-high"
				const usageOnly = `data: {"response":{"responseId":"usage-only-fixture","usageMetadata":{"promptTokenCount":900}}}` + "\n\n"
				const completed = `data: {"response":{"responseId":"completed-fixture","candidates":[{"content":{"parts":[{"text":"fixture answer"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":3}}}` + "\n\n"
				account := newStreamBillingAccount(1462, 0, 1)
				account.Platform, account.Type = service.PlatformAntigravity, service.AccountTypeOAuth
				account.Credentials = map[string]any{
					"access_token":  "synthetic-ac146-access-token",
					"project_id":    "fixture-project",
					"model_mapping": map[string]any{model: model},
				}
				h := newStreamBillingHarness(t, false, []*service.Account{account}, map[int64][]streamBillingUpstreamStep{
					account.ID: {{body: usageOnly}, {body: completed}},
				})
				t.Cleanup(h.cleanup)
				h.group.Platform = service.PlatformAntigravity
				provider := service.NewAntigravityTokenProvider(nil, nil, nil)
				upstream := &ac146AntigravityUpstream{streamBillingUpstream: h.upstream}
				settings := service.NewSettingService(nil, nil)
				h.handler.antigravityGatewayService = service.NewAntigravityGatewayService(nil, nil, nil, provider, nil, upstream, settings, nil)

				w := serve(h.handler, h.apiKey, `{"model":"`+model+`","stream":true,`+tc.input+`}`)
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				require.Contains(t, w.Body.String(), "fixture answer")
				require.NotContains(t, w.Body.String(), "usage-only-fixture")
				require.Equal(t, []string{"/v1internal:streamGenerateContent", "/v1internal:streamGenerateContent"}, upstream.paths)
				require.Equal(t, 2, h.upstream.callCount(account.ID))
				logs := h.usage.snapshot()
				require.Len(t, logs, 1)
				require.Equal(t, 8, logs[0].InputTokens)
				require.Equal(t, 3, logs[0].OutputTokens)
				_, billingCalls := h.billing.snapshot()
				require.Equal(t, 1, billingCalls)
			})
		})
	}
}

type ac146AntigravityUpstream struct {
	*streamBillingUpstream
	paths []string
}

func (u *ac146AntigravityUpstream) Do(req *http.Request, proxy string, accountID int64, concurrency int) (*http.Response, error) {
	u.paths = append(u.paths, req.URL.Path)
	return u.streamBillingUpstream.Do(req, proxy, accountID, concurrency)
}

func TestV06AC146AntigravityCompatDispatchRequiresOAuth(t *testing.T) {
	require.False(t, shouldUseAntigravityCompat(nil))
	for _, accountType := range []string{service.AccountTypeAPIKey, service.AccountTypeUpstream} {
		require.False(t, shouldUseAntigravityCompat(&service.Account{Platform: service.PlatformAntigravity, Type: accountType}), accountType)
	}
	require.False(t, shouldUseAntigravityCompat(&service.Account{Platform: service.PlatformGemini, Type: service.AccountTypeOAuth}))
	require.True(t, shouldUseAntigravityCompat(&service.Account{Platform: service.PlatformAntigravity, Type: service.AccountTypeOAuth}))
}
