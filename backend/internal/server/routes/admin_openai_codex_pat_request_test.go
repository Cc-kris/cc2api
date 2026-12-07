//go:build unit

package routes

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const codexPATRequestAdminToken = "Bearer admin-test-token"

const codexPATRequestValidBody = `{"email":"user@example.com","chatgpt_user_id":"user-1","chatgpt_account_id":"acct-1","chatgpt_plan_type":"plus","chatgpt_account_is_fedramp":false}`

// codexPATRequestTransport is an in-process RoundTripper. It counts calls and
// never opens a socket.
type codexPATRequestTransport struct {
	calls int
}

func (f *codexPATRequestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	f.calls++
	status := http.StatusUnauthorized
	body := `{"error":"unauthorized"}`
	if req.Header.Get("Authorization") == "Bearer at-good-token" {
		status = http.StatusOK
		body = codexPATRequestValidBody
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}, nil
}

// recordingAdminService records CreateAccount calls and reports every proxy ID
// as unresolved. Methods it does not override panic through the nil embedding.
type recordingAdminService struct {
	service.AdminService
	created []*service.CreateAccountInput
}

func (s *recordingAdminService) GetProxy(context.Context, int64) (*service.Proxy, error) {
	return nil, nil
}

// CreateAccount mirrors the mixed-channel consent rule: without
// SkipMixedChannelCheck it returns a MixedChannelError and persists nothing.
func (s *recordingAdminService) CreateAccount(_ context.Context, input *service.CreateAccountInput) (*service.Account, error) {
	if !input.SkipMixedChannelCheck {
		return nil, &service.MixedChannelError{
			GroupID:         9,
			GroupName:       "Secret Group",
			CurrentPlatform: "openai",
			OtherPlatform:   "anthropic",
		}
	}
	s.created = append(s.created, input)
	return &service.Account{
		ID:          5,
		Name:        input.Name,
		Platform:    input.Platform,
		Type:        input.Type,
		Credentials: input.Credentials,
		Extra:       input.Extra,
	}, nil
}

// newCodexPATRequestRouter builds the real admin route registration behind a
// stand-in admin auth check. The real middleware is applied by RegisterAdminRoutes.
func newCodexPATRequestRouter(t *testing.T, transport *codexPATRequestTransport, adminSvc *recordingAdminService) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)

	oauthSvc := service.NewOpenAIOAuthService(nil, nil)
	t.Cleanup(oauthSvc.Stop)
	oauthSvc.SetCodexPATRoundTripper(transport)

	handlers := &handler.Handlers{Admin: &handler.AdminHandlers{
		OpenAIOAuth: adminhandler.NewOpenAIOAuthHandler(oauthSvc, adminSvc, nil, nil),
	}}

	router := gin.New()
	admin := router.Group("/api/v1/admin")
	admin.Use(func(c *gin.Context) {
		if c.GetHeader("Authorization") != codexPATRequestAdminToken {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"code": 401, "message": "unauthorized"})
			return
		}
		c.Next()
	})
	registerOpenAIOAuthRoutes(admin, handlers)
	return router
}

func doCodexPATRequest(router *gin.Engine, auth, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/openai/create-from-codex-pat", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// newCodexPATRealAuthRouter registers the same routes behind the production
// NewAdminAuthMiddleware. Services are nil, so only credential-less requests can
// pass through it. Those are rejected before any service is touched.
func newCodexPATRealAuthRouter(t *testing.T, transport *codexPATRequestTransport, adminSvc *recordingAdminService) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)

	oauthSvc := service.NewOpenAIOAuthService(nil, nil)
	t.Cleanup(oauthSvc.Stop)
	oauthSvc.SetCodexPATRoundTripper(transport)

	handlers := &handler.Handlers{Admin: &handler.AdminHandlers{
		OpenAIOAuth: adminhandler.NewOpenAIOAuthHandler(oauthSvc, adminSvc, nil, nil),
	}}

	router := gin.New()
	admin := router.Group("/api/v1/admin")
	admin.Use(gin.HandlerFunc(middleware.NewAdminAuthMiddleware(nil, nil, nil, nil)))
	registerOpenAIOAuthRoutes(admin, handlers)
	return router
}

func TestCodexPATCreateRequestWithoutAdminAuthNeverValidatesOrPersists(t *testing.T) {
	transport := &codexPATRequestTransport{}
	adminSvc := &recordingAdminService{}
	router := newCodexPATRealAuthRouter(t, transport, adminSvc)

	rec := doCodexPATRequest(router, "", `{"access_token":"at-good-token"}`)

	require.Equal(t, http.StatusUnauthorized, rec.Code)
	require.Equal(t, 0, transport.calls, "unauthenticated request must not reach PAT validation")
	require.Empty(t, adminSvc.created, "unauthenticated request must not persist an account")
	require.NotContains(t, rec.Body.String(), "at-good-token")
}

func TestCodexPATCreateRequestRejectsInvalidTokenWithoutPersisting(t *testing.T) {
	transport := &codexPATRequestTransport{}
	adminSvc := &recordingAdminService{}
	router := newCodexPATRequestRouter(t, transport, adminSvc)

	rec := doCodexPATRequest(router, codexPATRequestAdminToken, `{"access_token":"at-bad-token"}`)

	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, 1, transport.calls)
	require.Empty(t, adminSvc.created)
	require.NotContains(t, rec.Body.String(), "at-bad-token")
}

func TestCodexPATCreateRequestMixedChannelNeedsConsentAndStaysSanitized(t *testing.T) {
	transport := &codexPATRequestTransport{}
	adminSvc := &recordingAdminService{}
	router := newCodexPATRequestRouter(t, transport, adminSvc)

	rec := doCodexPATRequest(router, codexPATRequestAdminToken, `{"access_token":"at-good-token"}`)

	require.Equal(t, http.StatusConflict, rec.Code)
	require.Empty(t, adminSvc.created, "a conflict without consent must not persist")
	raw := rec.Body.String()
	require.Contains(t, raw, `"mixed_channel_warning"`)
	for _, leak := range []string{"Secret Group", "anthropic", "at-good-token", "access_token"} {
		require.NotContains(t, raw, leak)
	}
}

func TestCodexPATCreateRequestWithConsentPersistsAndReturnsRedactedAccount(t *testing.T) {
	transport := &codexPATRequestTransport{}
	adminSvc := &recordingAdminService{}
	router := newCodexPATRequestRouter(t, transport, adminSvc)

	rec := doCodexPATRequest(router, codexPATRequestAdminToken,
		`{"access_token":"at-good-token","confirm_mixed_channel_risk":true,"credential_extras":{"refresh_token":"rt-injected","custom":"kept"}}`)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, 1, transport.calls)
	require.Len(t, adminSvc.created, 1)

	persisted := adminSvc.created[0]
	require.True(t, persisted.SkipMixedChannelCheck)
	require.Equal(t, service.OpenAIAuthModePersonalAccessToken, persisted.Credentials["auth_mode"])
	require.Equal(t, "at-good-token", persisted.Credentials["access_token"])
	require.NotContains(t, persisted.Credentials, "refresh_token", "caller extras must not inject protected fields")
	require.Equal(t, "kept", persisted.Credentials["custom"])

	raw := rec.Body.String()
	require.NotContains(t, raw, "at-good-token", "response must not echo the token")
	require.NotContains(t, raw, "rt-injected")
}

func TestCodexPATCreateRequestUnresolvedProxyFailsClosedBeforeValidation(t *testing.T) {
	transport := &codexPATRequestTransport{}
	adminSvc := &recordingAdminService{}
	router := newCodexPATRequestRouter(t, transport, adminSvc)

	rec := doCodexPATRequest(router, codexPATRequestAdminToken,
		`{"access_token":"at-good-token","proxy_id":42,"confirm_mixed_channel_risk":true}`)

	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, 0, transport.calls, "an unresolved proxy must not fall back to a direct validation call")
	require.Empty(t, adminSvc.created)
	require.NotContains(t, rec.Body.String(), "at-good-token")
}
