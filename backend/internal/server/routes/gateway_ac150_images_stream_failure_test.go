package routes

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	servermiddleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// ac150ImagesOAuthUpstream scripts one in-process SSE body per dispatch and
// records what the gateway sent. It opens no socket.
type ac150ImagesOAuthUpstream struct {
	service.HTTPUpstream
	body string

	calls      int
	urls       []string
	auths      []string
	toolTypes  []string
	accountIDs []int64
}

func (u *ac150ImagesOAuthUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.calls++
	u.urls = append(u.urls, req.URL.String())
	u.auths = append(u.auths, req.Header.Get("Authorization"))
	u.accountIDs = append(u.accountIDs, accountID)
	wire := []byte{}
	if req.Body != nil {
		wire, _ = io.ReadAll(req.Body)
	}
	u.toolTypes = append(u.toolTypes, gjson.GetBytes(wire, "tools.0.type").String())
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(u.body)),
	}, nil
}

type ac150SSEFrame struct {
	event string
	data  string
}

// ac150ImagesSSEFrames validates the entire wire, not just recognized lines.
// This image writer emits exactly one event line and one JSON data line per
// frame; silently dropping any other bytes could hide a duplicate JSON error.
func ac150ImagesSSEFrames(body string) ([]ac150SSEFrame, error) {
	wire, complete := strings.CutSuffix(body, "\n\n")
	if !complete || wire == "" {
		return nil, fmt.Errorf("image stream lacks complete frames")
	}
	var frames []ac150SSEFrame
	for _, raw := range strings.Split(wire, "\n\n") {
		eventLine, dataLine, found := strings.Cut(raw, "\n")
		event, hasEvent := strings.CutPrefix(eventLine, "event: ")
		data, hasData := strings.CutPrefix(dataLine, "data: ")
		if !found || !hasEvent || event == "" || !hasData || strings.ContainsAny(data, "\r\n") || !gjson.Valid(data) {
			return nil, fmt.Errorf("invalid image SSE frame: %q", raw)
		}
		frames = append(frames, ac150SSEFrame{event: event, data: data})
	}
	return frames, nil
}

func TestAC150ImagesSSEFramesRejectsHiddenOrIncompleteBytes(t *testing.T) {
	const valid = "event: error\ndata: {\"type\":\"error\",\"error\":{\"message\":\"fixture\"}}\n\n"
	frames, err := ac150ImagesSSEFrames(valid)
	require.NoError(t, err)
	require.Len(t, frames, 1)
	for _, tc := range []struct{ name, wire string }{
		{"empty", ""},
		{"missing terminator", strings.TrimSuffix(valid, "\n\n")},
		{"raw JSON prefix", "{\"error\":{}}\n" + valid},
		{"raw JSON suffix in frame", strings.TrimSuffix(valid, "\n\n") + "\n{\"error\":{}}\n\n"},
		{"raw JSON separate frame", valid + "{\"error\":{}}\n\n"},
		{"duplicate data line", "event: error\ndata: {}\ndata: {}\n\n"},
		{"duplicate event line", "event: error\nevent: error\ndata: {}\n\n"},
		{"invalid JSON", "event: error\ndata: {\n\n"},
		{"successful DONE", "event: error\ndata: [DONE]\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ac150ImagesSSEFrames(tc.wire)
			require.Error(t, err)
		})
	}
}

func ac150ImagesOAuthAccount(id int64, priority int, groupID int64) service.Account {
	return service.Account{
		ID: id, Name: "ac150-images-oauth", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
		Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: priority,
		Credentials: map[string]any{"access_token": "ac150-synthetic-oauth-token"},
		GroupIDs:    []int64{groupID},
	}
}

// serveAC150ImagesOAuthRoute sends one POST /v1/images/generations through the
// real RegisterGatewayRoutes with two OAuth accounts in one image-enabled group.
func serveAC150ImagesOAuthRoute(t *testing.T, stream bool, upstreamBody string) (*httptest.ResponseRecorder, *ac150ImagesOAuthUpstream) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	var groupID int64 = 79
	group := &service.Group{
		ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive,
		FailoverOnAnyError: true, AllowImageGeneration: true,
	}
	accounts := []service.Account{
		ac150ImagesOAuthAccount(9911, 0, groupID),
		ac150ImagesOAuthAccount(9912, 1, groupID),
	}
	upstream := &ac150ImagesOAuthUpstream{body: upstreamBody}
	cfg := &config.Config{RunMode: config.RunModeSimple, Gateway: config.GatewayConfig{MaxBodySize: config.DefaultMaxRequestBodySize}}
	cfg.Default.RateMultiplier = 1
	cfg.Gateway.FailoverOnAnyError = true
	cfg.Gateway.MaxAccountSwitches = 2
	billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCache.Stop)
	gatewayService := service.NewOpenAIGatewayService(
		&ac150AccountRepo{accounts: accounts},
		nil, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billingCache, upstream,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
	)
	openAIHandler := handler.NewOpenAIGatewayHandler(gatewayService, service.NewConcurrencyService(nil), billingCache,
		service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, cfg)

	router := gin.New()
	RegisterGatewayRoutes(
		router,
		&handler.Handlers{Gateway: &handler.GatewayHandler{}, OpenAIGateway: openAIHandler},
		servermiddleware.APIKeyAuthMiddleware(func(c *gin.Context) {
			key := &service.APIKey{
				ID: 1911, UserID: 1911, GroupID: &groupID, Group: group,
				User: &service.User{ID: 1911, Status: service.StatusActive},
			}
			c.Set(string(servermiddleware.ContextKeyAPIKey), key)
			c.Set(string(servermiddleware.ContextKeyUser), servermiddleware.AuthSubject{UserID: 1911})
			c.Next()
		}),
		nil, nil, nil, service.NewSettingService(gatewayRouteParitySettings{}, cfg),
		cfg,
	)

	body := fmt.Sprintf(`{"model":"gpt-image-2","prompt":"AC150 routes images synthetic","stream":%t}`, stream)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	return rec, upstream
}

// TestAC150ImagesGatewayRoutesOAuthStreamFailureSingleError checks the streamed
// image path after one preview: the gateway writes the preview once, one error
// frame, no completion, and no dispatch to the backup account.
func TestAC150ImagesGatewayRoutesOAuthStreamFailureSingleError(t *testing.T) {
	partial := `{"type":"response.image_generation_call.partial_image","partial_image_index":0,"partial_image_b64":"aW1hZ2U="}`
	failed := `{"type":"response.failed","response":{"id":"resp_ac150_images_routes","status":"failed","error":{"type":"image_generation_user_error","code":"moderation_blocked","param":"prompt","message":"Synthetic image request rejected"}}}`
	sse := "event: response.image_generation_call.partial_image\ndata: " + partial + "\n\n" +
		"event: response.failed\ndata: " + failed + "\n\n"
	rec, upstream := serveAC150ImagesOAuthRoute(t, true, sse)

	require.Equal(t, 1, upstream.calls, "a failure after a preview must not dispatch to the backup account")
	require.Equal(t, []int64{9911}, upstream.accountIDs)
	require.Equal(t, []string{"https://chatgpt.com/backend-api/codex/responses"}, upstream.urls)
	require.Equal(t, []string{"Bearer ac150-synthetic-oauth-token"}, upstream.auths)
	require.Equal(t, []string{"image_generation"}, upstream.toolTypes)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	frames, err := ac150ImagesSSEFrames(rec.Body.String())
	require.NoError(t, err, rec.Body.String())
	require.Len(t, frames, 2, rec.Body.String())
	require.Equal(t, "image_generation.partial_image", frames[0].event)
	require.Equal(t, "aW1hZ2U=", gjson.Get(frames[0].data, "b64_json").String())
	require.Equal(t, "error", frames[1].event)
	require.JSONEq(t, `{"type":"error","error":{"type":"image_generation_user_error","code":"moderation_blocked","param":"prompt","message":"Synthetic image request rejected"}}`, frames[1].data)

	errorFrames, completedFrames := 0, 0
	for _, f := range frames {
		switch {
		case f.event == "error":
			errorFrames++
		case strings.HasSuffix(f.event, ".completed"):
			completedFrames++
		}
	}
	require.Equal(t, 1, errorFrames, rec.Body.String())
	require.Zero(t, completedFrames, "no successful completion may follow the failure")
	require.NotContains(t, rec.Body.String(), "ac150-synthetic-oauth-token", "upstream credential must not reach the client")
}

// TestAC150ImagesGatewayRoutesOAuthBufferedSingleError is the buffered control:
// the same upstream failure without streaming yields one JSON error and one dispatch.
func TestAC150ImagesGatewayRoutesOAuthBufferedSingleError(t *testing.T) {
	failed := `{"type":"response.failed","response":{"id":"resp_ac150_images_routes","status":"failed","error":{"type":"image_generation_user_error","code":"moderation_blocked","param":"prompt","message":"Synthetic image request rejected"}}}`
	sse := "event: response.failed\ndata: " + failed + "\n\n"
	rec, upstream := serveAC150ImagesOAuthRoute(t, false, sse)

	require.Equal(t, 1, upstream.calls, "the classified failure must not dispatch to the backup account")
	require.Equal(t, []int64{9911}, upstream.accountIDs)
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	require.JSONEq(t, `{"error":{"type":"image_generation_user_error","code":"moderation_blocked","param":"prompt","message":"Synthetic image request rejected"}}`, rec.Body.String())
}
