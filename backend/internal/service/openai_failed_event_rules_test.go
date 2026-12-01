package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIResponseFailedSemanticRulesAcrossRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const message = "fixture request invalid"
	const custom = "fixture mapped error"
	const wire = `data: {"type":"response.failed","response":{"id":"resp_fixture","status":"failed","error":{"type":"invalid_request_error","code":"fixture_code","message":"` + message + `"}}}` + "\n\n"
	svc := &OpenAIGatewayService{cfg: &config.Config{}, toolCorrector: NewCodexToolCorrector()}
	for _, route := range []string{"chat buffered", "chat streaming", "messages buffered", "messages streaming", "responses native", "responses passthrough"} {
		for _, platform := range []string{PlatformOpenAI, PlatformGrok} {
			for _, mode := range []string{"match", "wrong platform", "wrong status", "guarded capacity", "committed compatibility stream"} {
				if (mode == "guarded capacity" && !strings.HasPrefix(route, "responses")) ||
					(mode == "committed compatibility stream" && route != "chat streaming" && route != "messages streaming") {
					continue
				}
				t.Run(route+"/"+platform+"/"+mode, func(t *testing.T) {
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
					body := wire
					localService := svc
					if mode == "guarded capacity" {
						body = "event: response.failed\n" + strings.ReplaceAll(strings.ReplaceAll(wire, `"type":"response.failed",`, ""), "invalid_request_error", "rate_limit_error")
						cfg := &config.Config{}
						cfg.Gateway.OpenAIFirstOutputTimeoutSeconds = 1
						localService = &OpenAIGatewayService{cfg: cfg, toolCorrector: NewCodexToolCorrector()}
					}
					if mode == "committed compatibility stream" {
						c.Data(http.StatusOK, "text/event-stream", []byte(": existing output\n\n"))
					}
					resp := &http.Response{StatusCode: 200, Header: http.Header{"X-Request-Id": {"fixture-id"}, "Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body))}
					acct := &Account{ID: 98, Platform: platform, Type: AccountTypeAPIKey}
					rulePlatform, ruleStatus := platform, http.StatusBadRequest
					if mode == "wrong platform" {
						if platform == PlatformOpenAI {
							rulePlatform = PlatformGrok
						} else {
							rulePlatform = PlatformOpenAI
						}
					}
					if mode == "wrong status" || mode == "guarded capacity" {
						ruleStatus = http.StatusTooManyRequests
					}
					rule := &model.ErrorPassthroughRule{Enabled: true, Platforms: []string{rulePlatform}, ErrorCodes: []int{ruleStatus}, Keywords: []string{"fixture_code"}, MatchMode: model.MatchModeAll, PassthroughCode: true}
					customMessage := custom
					rule.CustomMessage = &customMessage
					rules := &ErrorPassthroughService{}
					rules.setLocalCache([]*model.ErrorPassthroughRule{rule})
					BindErrorPassthroughService(c, rules)
					var err error
					start := time.Now()
					switch route {
					case "chat buffered":
						_, err = localService.handleChatBufferedStreamingResponse(resp, c, acct, "gpt-test", "gpt-test", "gpt-test", start)
					case "chat streaming":
						_, err = localService.handleChatStreamingResponse(resp, c, acct, "gpt-test", "gpt-test", "gpt-test", false, start)
					case "messages buffered":
						_, err = localService.handleAnthropicBufferedStreamingResponse(resp, c, "gpt-test", "gpt-test", "gpt-test", start, acct)
					case "messages streaming":
						_, err = localService.handleAnthropicStreamingResponse(resp, c, "gpt-test", "gpt-test", "gpt-test", start, acct)
					case "responses native":
						_, err = localService.handleStreamingResponse(c.Request.Context(), resp, c, acct, start, "gpt-test", "gpt-test")
					case "responses passthrough":
						_, err = localService.handleStreamingResponsePassthrough(c.Request.Context(), resp, c, acct, start, "gpt-test", "gpt-test")
					}
					if strings.HasPrefix(mode, "wrong") {
						require.NotContains(t, rec.Body.String(), custom)
						require.False(t, IsResponseCommitted(c))
						return
					}
					require.Error(t, err)
					require.True(t, IsResponseCommitted(c))
					if mode == "committed compatibility stream" {
						require.Equal(t, http.StatusOK, rec.Code)
						require.Equal(t, "text/event-stream", rec.Header().Get("Content-Type"))
						require.Equal(t, 1, strings.Count(rec.Body.String(), custom))
						require.NotContains(t, rec.Body.String(), "[DONE]")
					} else {
						require.Equal(t, ruleStatus, rec.Code)
						require.Equal(t, "application/json; charset=utf-8", rec.Header().Get("Content-Type"))
						require.Equal(t, "upstream_error", gjson.Get(rec.Body.String(), "error.type").String())
						require.Equal(t, custom, gjson.Get(rec.Body.String(), "error.message").String())
						if strings.HasPrefix(route, "messages") {
							require.Equal(t, "error", gjson.Get(rec.Body.String(), "type").String())
						}
					}
					rawEvents, _ := c.Get(OpsUpstreamErrorsKey)
					events, _ := rawEvents.([]*OpsUpstreamErrorEvent)
					require.Len(t, events, 1)
					require.Equal(t, platform, events[0].Platform)
					require.Equal(t, acct.ID, events[0].AccountID)
					require.Equal(t, ruleStatus, events[0].UpstreamStatusCode)
					require.Equal(t, "fixture-id", events[0].UpstreamRequestID)
					require.Equal(t, route == "responses passthrough", events[0].Passthrough)
					require.Equal(t, message, events[0].Message)
				})
			}
		}
	}
}
