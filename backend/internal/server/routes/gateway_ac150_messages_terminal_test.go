package routes

import (
	"fmt"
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

// newAC150MessagesRouter wires the real RegisterGatewayRoutes so that POST
// /v1/messages on an OpenAI group reaches the OpenAI Messages bridge. The group
// allows Messages dispatch. Both accounts are synthetic, and the upstream is the
// in-process scripted upstream shared with the Chat route tests.
func newAC150MessagesRouter(t *testing.T, primaryID, backupID int64, scripts map[int64][]string) (*gin.Engine, *ac150ChatScriptedUpstream) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	var groupID int64 = 81
	group := &service.Group{ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive, FailoverOnAnyError: true, AllowMessagesDispatch: true, RateMultiplier: 1, Hydrated: true}
	accounts := []service.Account{ac150ChatAccount(primaryID, 0), ac150ChatAccount(backupID, 1)}
	for i := range accounts {
		accounts[i].GroupIDs = []int64{groupID}
	}
	upstream := &ac150ChatScriptedUpstream{scripts: scripts}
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
				ID: 1912, UserID: 1912, GroupID: &groupID, Group: group,
				User: &service.User{ID: 1912, Status: service.StatusActive, Balance: 10},
			}
			c.Set(string(servermiddleware.ContextKeyAPIKey), key)
			c.Set(string(servermiddleware.ContextKeyUser), servermiddleware.AuthSubject{UserID: 1912})
			c.Next()
		}),
		nil, nil, nil, service.NewSettingService(gatewayRouteParitySettings{}, cfg),
		cfg,
	)
	return router, upstream
}

func serveAC150MessagesRoute(router *gin.Engine, stream bool) *httptest.ResponseRecorder {
	body := fmt.Sprintf(`{"model":"gpt-5.5","max_tokens":32,"stream":%t,"messages":[{"role":"user","content":"AC150 messages routes synthetic"}]}`, stream)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

type ac150MessagesEvent struct {
	name string
	data string
}

// ac150MessagesStreamEvents splits an Anthropic SSE body into its named events.
func ac150MessagesStreamEvents(wire string) []ac150MessagesEvent {
	var out []ac150MessagesEvent
	for _, frame := range strings.Split(strings.TrimSuffix(wire, "\n\n"), "\n\n") {
		name, rest, ok := strings.Cut(frame, "\n")
		if !ok {
			continue
		}
		out = append(out, ac150MessagesEvent{
			name: strings.TrimPrefix(name, "event: "),
			data: strings.TrimPrefix(rest, "data: "),
		})
	}
	return out
}

// Pre-output: the primary account's upstream emits response.failed before any
// output. The registered /v1/messages route must fail over once to the backup.
// The client sees only the backup's text and one message_stop, with no raw
// Responses failure and no Anthropic error event.
func TestAC150RoutesMessagesStreamPreOutputFailedFailsOverToBackup(t *testing.T) {
	const primaryID, backupID = int64(9811), int64(9812)
	router, upstream := newAC150MessagesRouter(t, primaryID, backupID, map[int64][]string{
		primaryID: {ac150ChatFrame(ac150ChatCreated) + ac150ChatFrame(ac150ChatFailed)},
		backupID:  {ac150ChatFrame(ac150ChatCreated) + ac150ChatFrame(ac150ChatDelta) + ac150ChatFrame(ac150ChatCompleted)},
	})
	rec := serveAC150MessagesRoute(router, true)

	ids, paths := upstream.dispatches()
	require.Equal(t, []int64{primaryID, backupID}, ids, "pre-output failure dispatches once to the backup, then stops")
	for _, path := range paths {
		require.Equal(t, "/v1/responses", path)
	}
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Header().Get("Content-Type"), "text/event-stream")
	wire := rec.Body.String()
	require.NotContains(t, wire, "response.failed", "raw Responses failure must not reach the client")
	require.NotContains(t, wire, "Synthetic upstream rate limit detail", "failed primary detail must not leak")
	require.NotContains(t, wire, "event: error\n", "a recovered stream must not end in an error event")

	events := ac150MessagesStreamEvents(wire)
	require.NotEmpty(t, events, wire)
	var text string
	stops := 0
	for _, ev := range events {
		require.True(t, gjson.Valid(ev.data), "non-JSON data frame: %q", ev.data)
		if ev.name == "message_stop" {
			stops++
		}
		text += gjson.Get(ev.data, "delta.text").String()
	}
	require.Equal(t, 1, stops, wire)
	require.Equal(t, "Visible partial text.", text, "only the backup's text is visible, once")
	require.Equal(t, "message_stop", events[len(events)-1].name, wire)
}

// Post-output: the primary emits text, then response.failed. Failover is not
// allowed once output is committed, so the backup must not be dispatched. The
// client gets the text once and exactly one Anthropic error event at the end.
func TestAC150RoutesMessagesStreamPostOutputFailedSingleErrorNoReplay(t *testing.T) {
	const primaryID, backupID = int64(9831), int64(9832)
	router, upstream := newAC150MessagesRouter(t, primaryID, backupID, map[int64][]string{
		primaryID: {ac150ChatFrame(ac150ChatCreated) + ac150ChatFrame(ac150ChatDelta) + ac150ChatFrame(ac150ChatFailed) + ac150ChatFrame(ac150ChatCompleted)},
		backupID:  {ac150ChatFrame(ac150ChatCreated) + ac150ChatFrame(ac150ChatDelta) + ac150ChatFrame(ac150ChatCompleted)},
	})
	rec := serveAC150MessagesRoute(router, true)

	ids, _ := upstream.dispatches()
	require.Equal(t, []int64{primaryID}, ids, "committed output is never replayed on the backup")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Header().Get("Content-Type"), "text/event-stream")
	wire := rec.Body.String()
	require.NotContains(t, wire, "response.failed", "raw Responses failure must not reach the client")
	require.NotContains(t, wire, "response.completed", "the trailing upstream completed must not be replayed")
	require.NotContains(t, wire, "event: message_stop\n", "no successful terminal after a failed upstream")
	require.NotContains(t, wire, `"stop_reason":"end_turn"`, "no fabricated success")
	require.NotContains(t, wire, "Synthetic upstream rate limit detail", "raw upstream detail stays internal by default")
	require.Equal(t, 1, strings.Count(wire, "Visible partial text."), "delta appears once")

	events := ac150MessagesStreamEvents(wire)
	require.NotEmpty(t, events, wire)
	errorEvents := 0
	for _, ev := range events {
		if ev.name == "error" {
			errorEvents++
		}
	}
	require.Equal(t, 1, errorEvents, wire)
	last := events[len(events)-1]
	require.Equal(t, "error", last.name, "the single error event must terminate the stream: %s", wire)
	require.True(t, gjson.Valid(last.data), last.data)
	require.Equal(t, "error", gjson.Get(last.data, "type").String(), last.data)
	require.Equal(t, "rate_limit_error", gjson.Get(last.data, "error.type").String(), last.data)
	require.Equal(t, "Upstream rate limit exceeded, please retry later", gjson.Get(last.data, "error.message").String(), "default sanitized message, raw detail not exposed")
	require.NotContains(t, last.data, "response.failed")
}

// Buffered (stream:false): the upstream SSE is read to its terminal before any
// client byte is written. A pre-output failed terminal on the primary must fail
// over once, and only the backup's completed terminal may become the single
// Anthropic JSON message.
func TestAC150RoutesMessagesBufferedPreOutputFailedFailsOverToBackup(t *testing.T) {
	const primaryID, backupID = int64(9841), int64(9842)
	router, upstream := newAC150MessagesRouter(t, primaryID, backupID, map[int64][]string{
		primaryID: {ac150ChatFrame(ac150ChatCreated) + ac150ChatFrame(ac150ChatFailed)},
		backupID:  {ac150ChatFrame(ac150ChatCreated) + ac150ChatFrame(ac150ChatDelta) + ac150ChatFrame(ac150ChatCompleted)},
	})
	rec := serveAC150MessagesRoute(router, false)

	ids, paths := upstream.dispatches()
	require.Equal(t, []int64{primaryID, backupID}, ids, "pre-output failure dispatches once to the backup, then stops")
	for _, path := range paths {
		require.Equal(t, "/v1/responses", path)
	}
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Header().Get("Content-Type"), "application/json")
	wire := rec.Body.String()
	require.True(t, gjson.Valid(wire), "buffered body must be one valid JSON value: %s", wire)
	require.Equal(t, "message", gjson.Get(wire, "type").String(), wire)
	require.Equal(t, "assistant", gjson.Get(wire, "role").String(), wire)
	require.Equal(t, "text", gjson.Get(wire, "content.0.type").String(), wire)
	require.Equal(t, "Visible partial text.", gjson.Get(wire, "content.0.text").String(), "only the backup's text, once")
	require.False(t, gjson.Get(wire, "error").Exists(), wire)
	require.NotContains(t, wire, "response.failed", "raw Responses failure must not reach the client")
	require.NotContains(t, wire, "Synthetic upstream rate limit detail", "failed primary detail must not leak")
}

// Pre-output exhaustion with stream:true: both accounts fail before any output.
// The client gets one Anthropic JSON error without opening SSE, no message_stop, and no
// raw Responses frame. The dispatch order is primary then backup, then stop.
func TestAC150RoutesMessagesStreamPreOutputFailedExhaustedSingleError(t *testing.T) {
	const primaryID, backupID = int64(9851), int64(9852)
	failedStream := ac150ChatFrame(ac150ChatCreated) + ac150ChatFrame(ac150ChatFailed)
	router, upstream := newAC150MessagesRouter(t, primaryID, backupID, map[int64][]string{
		primaryID: {failedStream},
		backupID:  {failedStream},
	})
	rec := serveAC150MessagesRoute(router, true)

	ids, paths := upstream.dispatches()
	require.Equal(t, []int64{primaryID, backupID}, ids, "both accounts are tried once, then failover stops")
	for _, path := range paths {
		require.Equal(t, "/v1/responses", path)
	}
	wire := rec.Body.String()
	require.NotEqual(t, http.StatusOK, rec.Code, "exhausted pre-output failure must not commit a 200 success: %s", wire)
	require.Equal(t, http.StatusTooManyRequests, rec.Code, "status follows the classified rate-limit failure: %s", wire)
	require.NotContains(t, rec.Header().Get("Content-Type"), "text/event-stream", "no SSE stream is opened before a pre-output failure")
	require.True(t, gjson.Valid(wire), "error body must be one valid JSON value: %s", wire)
	require.Equal(t, "error", gjson.Get(wire, "type").String(), wire)
	require.Equal(t, "rate_limit_error", gjson.Get(wire, "error.type").String(), wire)
	require.Equal(t, "Upstream rate limit exceeded, please retry later", gjson.Get(wire, "error.message").String(), "default sanitized message")
	require.False(t, gjson.Get(wire, "content").Exists(), "no success message body on exhaustion: %s", wire)
	require.NotContains(t, wire, "response.failed", "raw Responses failure must not reach the client")
	require.NotContains(t, wire, "message_stop", "no fabricated success terminal")
	require.NotContains(t, wire, `"stop_reason":"end_turn"`, "no fabricated success")
	require.NotContains(t, wire, "Synthetic upstream rate limit detail", "raw upstream detail stays internal by default")
}

// Pre-output exhaustion with stream:false: both accounts fail the buffered
// terminal. The client gets one Anthropic JSON error with the classified status,
// no message success body, and no raw detail.
func TestAC150RoutesMessagesBufferedPreOutputFailedExhaustedSingleError(t *testing.T) {
	const primaryID, backupID = int64(9861), int64(9862)
	failedStream := ac150ChatFrame(ac150ChatCreated) + ac150ChatFrame(ac150ChatFailed)
	router, upstream := newAC150MessagesRouter(t, primaryID, backupID, map[int64][]string{
		primaryID: {failedStream},
		backupID:  {failedStream},
	})
	rec := serveAC150MessagesRoute(router, false)

	ids, _ := upstream.dispatches()
	require.Equal(t, []int64{primaryID, backupID}, ids, "both accounts are tried once, then failover stops")
	wire := rec.Body.String()
	require.True(t, gjson.Valid(wire), "error body must be one valid JSON value: %s", wire)
	require.NotContains(t, wire, "response.failed", "raw Responses failure must not reach the client")
	require.False(t, gjson.Get(wire, "content").Exists(), "no success message body on exhaustion: %s", wire)
	require.NotContains(t, wire, `"stop_reason":"end_turn"`, "no fabricated success")
	require.Equal(t, "error", gjson.Get(wire, "type").String(), wire)
	require.Equal(t, "rate_limit_error", gjson.Get(wire, "error.type").String(), wire)
	require.Equal(t, "Upstream rate limit exceeded, please retry later", gjson.Get(wire, "error.message").String())
	require.NotContains(t, wire, "Synthetic upstream rate limit detail", "raw detail stays internal by default")
	require.Equal(t, http.StatusTooManyRequests, rec.Code, wire)
}
