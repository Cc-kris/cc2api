//go:build unit

package handler

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type geminiImageGateEndpoint struct {
	name   string
	path   string
	body   string
	params gin.Params
	call   func(*GatewayHandler, *gin.Context)
}

func geminiImageGateEndpoints(model string) []geminiImageGateEndpoint {
	return []geminiImageGateEndpoint{
		{
			name: "messages", path: "/v1/messages",
			body: `{"model":"` + model + `","max_tokens":16,"messages":[{"role":"user","content":"draw a cat"}]}`,
			call: (*GatewayHandler).Messages,
		},
		{
			name: "chat completions", path: "/v1/chat/completions",
			body: `{"model":"` + model + `","messages":[{"role":"user","content":"draw a cat"}]}`,
			call: (*GatewayHandler).ChatCompletions,
		},
		{
			name: "responses", path: "/v1/responses",
			body: `{"model":"` + model + `","input":"draw a cat"}`,
			call: (*GatewayHandler).Responses,
		},
		{
			name: "gemini native", path: "/v1beta/models/" + model + ":generateContent",
			body:   `{"contents":[{"role":"user","parts":[{"text":"draw a cat"}]}]}`,
			params: gin.Params{{Key: "modelAction", Value: "/" + model + ":generateContent"}},
			call:   (*GatewayHandler).GeminiV1BetaModels,
		},
	}
}

// runGeminiImageGateEndpoint 通过 newTestGatewayHandler 调用入口，返回响应与 gin 上下文。
// 账号选择成功时会写入 opsAccountIDKey，调用方据此判断请求是否进入选号。
func runGeminiImageGateEndpoint(t *testing.T, ep geminiImageGateEndpoint, group *service.Group, platform string) (*httptest.ResponseRecorder, *gin.Context) {
	t.Helper()
	const accountID = int64(9411)
	account := &service.Account{
		ID: accountID, Name: "image-gate", Platform: platform, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Concurrency: 1,
		AccountGroups: []service.AccountGroup{{AccountID: accountID, GroupID: group.ID}},
	}
	h, cleanup := newTestGatewayHandler(t, group, []*service.Account{account})
	t.Cleanup(cleanup)

	groupID := group.ID
	apiKey := &service.APIKey{
		ID: 9420, UserID: 9430, GroupID: &groupID, Group: group, Status: service.StatusActive,
		User: &service.User{ID: 9430, Concurrency: 10, Balance: 100},
	}
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	ctx := context.WithValue(context.Background(), ctxkey.Group, group)
	req := httptest.NewRequest(http.MethodPost, ep.path, bytes.NewBufferString(ep.body)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Params = ep.params
	if platform == service.PlatformAntigravity {
		c.Set(string(middleware.ContextKeyForcePlatform), service.PlatformAntigravity)
	}
	c.Set(string(middleware.ContextKeyAPIKey), apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.UserID, Concurrency: 10})

	ep.call(h, c)
	return recorder, c
}

func TestGatewayHandlers_GeminiImageGenerationDisabledGroupRejectsBeforeSelection(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, platform := range []string{service.PlatformGemini, service.PlatformAntigravity, service.PlatformComposite} {
		for _, ep := range geminiImageGateEndpoints("gemini-3-pro-image") {
			t.Run(platform+"/"+ep.name, func(t *testing.T) {
				group := &service.Group{
					ID: 9400, Hydrated: true, Platform: platform, Status: service.StatusActive,
					AllowImageGeneration: false,
				}
				recorder, c := runGeminiImageGateEndpoint(t, ep, group, platform)

				require.Equal(t, http.StatusBadRequest, recorder.Code)
				require.Contains(t, recorder.Body.String(), service.ImageGenerationPermissionMessage())
				_, reachedSelection := c.Get(opsAccountIDKey)
				require.False(t, reachedSelection, "account selection must not run when the gate rejects")
				// AC07：拒绝必须标为本地功能门禁，供 ops 归因，而不是上游容量错误。
				require.True(t, service.HasOpsClientBusinessLimited(c))
				reason, _ := c.Get(service.OpsClientBusinessLimitedReasonKey)
				require.Equal(t, service.OpsClientBusinessLimitedReasonLocalFeatureGate, reason)
			})
		}
	}
}

func TestGatewayHandlers_GeminiImageGenerationGateAllowsTextModelsAndEnabledGroups(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		name  string
		model string
		allow bool
	}{
		{name: "text model in disabled group", model: "gemini-3.7-flash", allow: false},
		{name: "image model in enabled group", model: "gemini-3-pro-image", allow: true},
	}
	for _, tc := range cases {
		for _, ep := range geminiImageGateEndpoints(tc.model)[:3] {
			t.Run(tc.name+"/"+ep.name, func(t *testing.T) {
				group := &service.Group{
					ID: 9402, Hydrated: true, Platform: service.PlatformGemini, Status: service.StatusActive,
					AllowImageGeneration: tc.allow,
				}
				recorder, _ := runGeminiImageGateEndpoint(t, ep, group, service.PlatformGemini)

				require.NotContains(t, recorder.Body.String(), service.ImageGenerationPermissionMessage())
			})
		}
	}
}
