package routes

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	servermiddleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// ac150ChatScriptedUpstream answers each dispatch for an account with the next
// scripted SSE body for that account. It records every dispatch. No socket is
// opened; the response body is a synthetic in-memory reader.
type ac150ChatScriptedUpstream struct {
	service.HTTPUpstream

	mu         sync.Mutex
	scripts    map[int64][]string
	accountIDs []int64
	paths      []string
}

func (u *ac150ChatScriptedUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.accountIDs = append(u.accountIDs, accountID)
	u.paths = append(u.paths, req.URL.Path)
	queue := u.scripts[accountID]
	body := ""
	if len(queue) > 0 {
		body = queue[0]
		u.scripts[accountID] = queue[1:]
	} else {
		body = ac150ChatFrame(`{"type":"response.failed","sequence_number":99,"response":{"id":"resp_unscripted","status":"failed","output":[],"error":{"code":"unscripted","message":"unscripted dispatch"}}}`)
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}, nil
}

func (u *ac150ChatScriptedUpstream) dispatches() ([]int64, []string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]int64(nil), u.accountIDs...), append([]string(nil), u.paths...)
}

func ac150ChatFrame(data string) string { return "data: " + data + "\n\n" }

const (
	ac150ChatCreated   = `{"type":"response.created","sequence_number":1,"response":{"id":"resp_ac150_chat_routes","object":"response","created_at":1794848626,"model":"gpt-5.5","status":"in_progress","output":[]}}`
	ac150ChatDelta     = `{"type":"response.output_text.delta","sequence_number":2,"output_index":0,"content_index":0,"item_id":"msg_ac150_chat_routes","delta":"Visible partial text."}`
	ac150ChatCompleted = `{"type":"response.completed","sequence_number":3,"response":{"id":"resp_ac150_chat_routes","object":"response","created_at":1794848626,"model":"gpt-5.5","status":"completed","output":[],"usage":{"input_tokens":7,"output_tokens":2,"total_tokens":9}}}`
	ac150ChatFailed    = `{"type":"response.failed","sequence_number":4,"response":{"id":"resp_ac150_chat_routes","object":"response","created_at":1794848626,"model":"gpt-5.5","status":"failed","output":[],"error":{"code":"rate_limit_exceeded","message":"Synthetic upstream rate limit detail."}}}`
)

func ac150ChatAccount(id int64, priority int) service.Account {
	return service.Account{
		ID: id, Name: "ac150-chat-acct", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Priority: priority,
		Credentials: map[string]any{"api_key": "sk-synthetic", "base_url": "https://api.example.test"},
		Extra:       map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceResponses)},
	}
}

// newAC150ChatRouter wires the real RegisterGatewayRoutes for /v1/chat/completions
// with two OpenAI API-key accounts in one group and the scripted upstream.
func newAC150ChatRouter(t *testing.T, primaryID, backupID int64, scripts map[int64][]string) (*gin.Engine, *ac150ChatScriptedUpstream) {
	t.Helper()
	upstream := &ac150ChatScriptedUpstream{scripts: scripts}
	return newAC150ChatRouterWithUpstream(t, primaryID, backupID, upstream), upstream
}

// newAC150ChatRouterWithUpstream is the same real route wiring with a caller
// supplied in-memory upstream, so a test can hook dispatches (for example to
// cancel the client context) without opening any socket.
func newAC150ChatRouterWithUpstream(t *testing.T, primaryID, backupID int64, upstream service.HTTPUpstream) *gin.Engine {
	t.Helper()
	accounts := []service.Account{ac150ChatAccount(primaryID, 0), ac150ChatAccount(backupID, 1)}
	return newAC150ChatRouterWithAccounts(t, service.PlatformOpenAI, accounts, upstream)
}

func newAC150ChatRouterWithAccounts(t *testing.T, platform string, accounts []service.Account, upstream service.HTTPUpstream) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	var groupID int64 = 79
	group := &service.Group{ID: groupID, Platform: platform, Status: service.StatusActive, FailoverOnAnyError: true, RateMultiplier: 1, Hydrated: true}
	for i := range accounts {
		accounts[i].GroupIDs = []int64{groupID}
	}
	cfg := &config.Config{RunMode: config.RunModeSimple, Gateway: config.GatewayConfig{MaxBodySize: config.DefaultMaxRequestBodySize}}
	cfg.Default.RateMultiplier = 1
	cfg.Gateway.FailoverOnAnyError = true
	cfg.Gateway.MaxAccountSwitches = 1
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
				User: &service.User{ID: 1911, Status: service.StatusActive, Balance: 10},
			}
			c.Set(string(servermiddleware.ContextKeyAPIKey), key)
			c.Set(string(servermiddleware.ContextKeyUser), servermiddleware.AuthSubject{UserID: 1911})
			c.Next()
		}),
		nil, nil, nil, service.NewSettingService(gatewayRouteParitySettings{}, cfg),
		cfg,
	)
	return router
}

func serveAC150ChatRoute(t *testing.T, router *gin.Engine, stream bool) *httptest.ResponseRecorder {
	t.Helper()
	body := fmt.Sprintf(`{"model":"gpt-5.5","stream":%t,"messages":[{"role":"user","content":"AC150 chat routes synthetic"}]}`, stream)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// ac150ChatStreamFrames splits a Chat SSE body into its data payloads and reports
// how many frames carry an error object, a finish_reason, or visible content.
func ac150ChatStreamFrames(t *testing.T, wire string) (payloads []string, errorFrames, finishFrames int, content string) {
	t.Helper()
	stream, complete := strings.CutSuffix(wire, "\n\n")
	require.True(t, complete, "incomplete SSE stream: %q", wire)
	frames := strings.Split(stream, "\n\n")
	for i, frame := range frames {
		data, ok := strings.CutPrefix(strings.TrimPrefix(frame, "event: error\n"), "data: ")
		require.True(t, ok && !strings.ContainsAny(data, "\r\n"), "invalid SSE frame: %q", frame)
		payloads = append(payloads, data)
		if data == "[DONE]" {
			require.Equal(t, len(frames)-1, i, "[DONE] must be last")
			continue
		}
		require.True(t, gjson.Valid(data), "invalid SSE JSON: %q", data)
		if gjson.Get(data, "error").Exists() {
			errorFrames++
			require.Equal(t, len(frames)-1, i, "error must terminate the stream")
			continue
		}
		if gjson.Get(data, "choices.0.finish_reason").Type != gjson.Null {
			finishFrames++
		}
		content += gjson.Get(data, "choices.0.delta.content").String()
	}
	return payloads, errorFrames, finishFrames, content
}

// Pre-output: the primary account's upstream emits response.failed before any
// output. The gateway must fail over to the backup, and the client must see only
// the backup's successful stream with no raw Responses failure frame.
func TestAC150ChatRoutesStreamPreOutputFailedFailsOverToBackup(t *testing.T) {
	const primaryID, backupID = int64(9711), int64(9712)
	router, upstream := newAC150ChatRouter(t, primaryID, backupID, map[int64][]string{
		primaryID: {ac150ChatFrame(ac150ChatCreated) + ac150ChatFrame(ac150ChatFailed)},
		backupID:  {ac150ChatFrame(ac150ChatCreated) + ac150ChatFrame(ac150ChatDelta) + ac150ChatFrame(ac150ChatCompleted)},
	})
	rec := serveAC150ChatRoute(t, router, true)

	ids, paths := upstream.dispatches()
	require.Equal(t, []int64{primaryID, backupID}, ids, "pre-output failure dispatches once to the backup, then stops")
	for _, path := range paths {
		require.Equal(t, "/v1/responses", path)
	}
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	wire := rec.Body.String()
	require.NotContains(t, wire, "response.failed", "raw Responses failure must not reach the client")
	require.NotContains(t, wire, "Synthetic upstream rate limit detail", "failed primary detail must not leak")
	payloads, errorFrames, finishFrames, content := ac150ChatStreamFrames(t, wire)
	require.Zero(t, errorFrames, wire)
	require.Equal(t, 1, finishFrames, wire)
	require.Equal(t, "Visible partial text.", content, "only the backup's text is visible, once")
	require.Equal(t, "[DONE]", payloads[len(payloads)-1])
}

// Pre-output exhaustion: both accounts fail before any output. The client must
// get exactly one error and no raw Responses frame or success.
func TestAC150ChatRoutesStreamPreOutputFailedExhaustedSingleError(t *testing.T) {
	const primaryID, backupID = int64(9721), int64(9722)
	failedStream := ac150ChatFrame(ac150ChatCreated) + ac150ChatFrame(ac150ChatFailed)
	router, upstream := newAC150ChatRouter(t, primaryID, backupID, map[int64][]string{
		primaryID: {failedStream},
		backupID:  {failedStream},
	})
	rec := serveAC150ChatRoute(t, router, true)

	ids, _ := upstream.dispatches()
	require.Equal(t, []int64{primaryID, backupID}, ids, "both accounts are tried once, then failover stops")
	wire := rec.Body.String()
	require.NotContains(t, wire, "response.failed", "raw Responses failure must not reach the client")
	require.NotContains(t, wire, `"finish_reason":"stop"`, "no fabricated success")
	require.Equal(t, 1, strings.Count(wire, `"error"`), "exactly one client error: %s", wire)
	require.NotEqual(t, http.StatusOK, rec.Code, "exhausted pre-output failure must not commit a 200 success: %s", wire)
}

// Post-output: the primary emits text, then response.failed. Failover is not
// allowed once output has been committed, so the backup must not be dispatched.
// The client gets the delta once and exactly one Chat error frame at the end.
func TestAC150ChatRoutesStreamPostOutputFailedSingleErrorNoReplay(t *testing.T) {
	const primaryID, backupID = int64(9731), int64(9732)
	router, upstream := newAC150ChatRouter(t, primaryID, backupID, map[int64][]string{
		primaryID: {ac150ChatFrame(ac150ChatCreated) + ac150ChatFrame(ac150ChatDelta) + ac150ChatFrame(ac150ChatFailed) + ac150ChatFrame(ac150ChatCompleted)},
		backupID:  {ac150ChatFrame(ac150ChatCreated) + ac150ChatFrame(ac150ChatDelta) + ac150ChatFrame(ac150ChatCompleted)},
	})
	rec := serveAC150ChatRoute(t, router, true)

	ids, _ := upstream.dispatches()
	require.Equal(t, []int64{primaryID}, ids, "committed output is never replayed on the backup")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	wire := rec.Body.String()
	require.NotContains(t, wire, "response.failed", "raw Responses failure must not reach the client")
	require.NotContains(t, wire, "response.completed", "the trailing upstream completed must not be replayed")
	payloads, errorFrames, finishFrames, content := ac150ChatStreamFrames(t, wire)
	require.Equal(t, 1, errorFrames, wire)
	require.Zero(t, finishFrames, "no successful finish after a failed terminal")
	require.Equal(t, "Visible partial text.", content, "delta appears once")
	require.Equal(t, 1, strings.Count(wire, `"error"`), wire)
	last := payloads[len(payloads)-1]
	require.Equal(t, "rate_limit_error", gjson.Get(last, "error.type").String(), "client error type from the sanitized rate-limit mapping: %s", last)
	require.Equal(t, "Upstream rate limit exceeded, please retry later", gjson.Get(last, "error.message").String(), "default sanitized message, raw detail not exposed")
	require.NotContains(t, wire, "Synthetic upstream rate limit detail", "raw upstream detail stays internal by default")
	require.NotContains(t, last, "response.failed")
}

// Buffered (stream:false): the upstream SSE is read to its terminal before any
// client byte is written. A pre-output failed terminal must fail over to the
// backup, and only the backup's completed terminal may become the JSON success.
func TestAC150ChatRoutesBufferedPreOutputFailedFailsOverToBackup(t *testing.T) {
	const primaryID, backupID = int64(9741), int64(9742)
	router, upstream := newAC150ChatRouter(t, primaryID, backupID, map[int64][]string{
		primaryID: {ac150ChatFrame(ac150ChatCreated) + ac150ChatFrame(ac150ChatFailed)},
		backupID:  {ac150ChatFrame(ac150ChatCreated) + ac150ChatFrame(ac150ChatDelta) + ac150ChatFrame(ac150ChatCompleted)},
	})
	rec := serveAC150ChatRoute(t, router, false)

	ids, _ := upstream.dispatches()
	require.Equal(t, []int64{primaryID, backupID}, ids)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	wire := rec.Body.String()
	require.True(t, gjson.Valid(wire), wire)
	require.NotContains(t, wire, "response.failed")
	require.Equal(t, "Visible partial text.", gjson.Get(wire, "choices.0.message.content").String())
	require.False(t, gjson.Get(wire, "error").Exists(), wire)
}

// Buffered exhaustion: both accounts fail the buffered terminal. The client gets
// one JSON error with no raw Responses failure and no success body.
func TestAC150ChatRoutesBufferedPreOutputFailedExhaustedSingleError(t *testing.T) {
	const primaryID, backupID = int64(9751), int64(9752)
	failedStream := ac150ChatFrame(ac150ChatCreated) + ac150ChatFrame(ac150ChatFailed)
	router, upstream := newAC150ChatRouter(t, primaryID, backupID, map[int64][]string{
		primaryID: {failedStream},
		backupID:  {failedStream},
	})
	rec := serveAC150ChatRoute(t, router, false)

	ids, _ := upstream.dispatches()
	require.Equal(t, []int64{primaryID, backupID}, ids)
	wire := rec.Body.String()
	require.True(t, gjson.Valid(wire), wire)
	require.NotContains(t, wire, "response.failed")
	require.False(t, gjson.Get(wire, "choices").Exists(), "no success body on exhaustion: %s", wire)
	require.Equal(t, "rate_limit_error", gjson.Get(wire, "error.type").String(), wire)
	require.NotEqual(t, http.StatusOK, rec.Code, wire)
	require.NotContains(t, wire, "Synthetic upstream rate limit detail", "raw detail stays internal by default")
}
