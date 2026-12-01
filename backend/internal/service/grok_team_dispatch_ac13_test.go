//go:build unit

package service

import (
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestAC13TeamCooldownUsesDispatchedModel(t *testing.T) {
	const alias = "gpt-5"
	const wireModel = "grok-4.5"
	const otherModel = "grok-4.3"
	const responses = `{"model":"gpt-5","input":"fixture","stream":false}`
	const chat = `{"model":"gpt-5","messages":[{"role":"user","content":"fixture"}],"stop":["fixture-stop"]}`
	const messages = `{"model":"gpt-5","max_tokens":32,"messages":[{"role":"user","content":"fixture"}]}`
	const completed = `{"id":"resp_fixture","status":"completed","model":"grok-4.5","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"fixture"}]}],"usage":{"input_tokens":2,"output_tokens":1}}`

	ws := func(s *OpenAIGatewayService, c *gin.Context, a *Account) error {
		payload := []byte(`{"type":"response.create","model":"gpt-5","input":"fixture"}`)
		_, err := s.proxyOpenAIWSHTTPBridgeTurn(c.Request.Context(), c, a, "synthetic-token", payload, len(payload), alias, "", "", "", "", 1, func([]byte) error { return nil })
		return err
	}
	for _, surface := range []struct {
		name, path, endpoint, model, clientModel, contentType, success string
		forward                                                        func(*OpenAIGatewayService, *gin.Context, *Account) error
	}{
		{"responses", "/v1/responses", "/responses", wireModel, alias, "application/json", completed,
			func(s *OpenAIGatewayService, c *gin.Context, a *Account) error {
				_, err := s.forwardGrokResponses(c.Request.Context(), c, a, []byte(responses), alias, false, time.Now())
				return err
			}},
		{"raw chat", "/v1/chat/completions", "/chat/completions", wireModel, alias, "application/json", t16GrokChatJSON(wireModel),
			func(s *OpenAIGatewayService, c *gin.Context, a *Account) error {
				_, err := s.ForwardAsChatCompletions(c.Request.Context(), c, a, []byte(chat), "", "")
				return err
			}},
		{"chat bridge", "/v1/chat/completions", "/responses", wireModel, alias, "text/event-stream", t16GrokResponsesSSE("", wireModel),
			func(s *OpenAIGatewayService, c *gin.Context, a *Account) error {
				body := []byte(`{"model":"gpt-5","messages":[{"role":"user","content":"fixture"}],"prompt_cache_key":"stable-session"}`)
				_, err := s.ForwardAsChatCompletions(c.Request.Context(), c, a, body, "", "")
				return err
			}},
		{"messages", "/v1/messages", "/responses", wireModel, alias, "text/event-stream", t16GrokResponsesSSE("", wireModel),
			func(s *OpenAIGatewayService, c *gin.Context, a *Account) error {
				_, err := s.ForwardAsAnthropic(c.Request.Context(), c, a, []byte(messages), "", "")
				return err
			}},
		{"ws bridge", "/v1/responses", "/responses", wireModel, alias, "text/event-stream", t16GrokResponsesSSE("", wireModel), ws},
		{"composer image", "/v1/responses", "/responses", grokComposerImageBridgeVisionModel, grokComposerImageBridgeVisionModel, "application/json", completed,
			func(s *OpenAIGatewayService, c *gin.Context, a *Account) error {
				_, _, err := s.describeGrokComposerImage(c.Request.Context(), c, a, "synthetic-token", "data:image/png;base64,AA==", 1)
				return err
			}},
		{"media generation", "/v1/images/generations", "/images/generations", "grok-imagine-image", "grok-imagine-image-quality", "application/json", `{"data":[{"url":"https://fixture.invalid/image.png"}]}`,
			func(s *OpenAIGatewayService, c *gin.Context, a *Account) error {
				body := []byte(`{"model":"grok-imagine","prompt":"fixture"}`)
				_, err := s.ForwardGrokMedia(c.Request.Context(), c, a, GrokMediaEndpointImagesGenerations, "", body, "application/json")
				return err
			}},
	} {
		t.Run(surface.name, func(t *testing.T) {
			for _, signal := range []string{"http 429", "exhausted success headers", "sse 429"} {
				if signal == "sse 429" && surface.name != "ws bridge" {
					continue
				}
				t.Run(signal, func(t *testing.T) {
					team := uniqueGrokTeamForTest("ac13-dispatch")
					account := ac13TeamGatewayAccount(5820, "synthetic-access-token", team, 1)
					mapping := account.Credentials["model_mapping"].(map[string]any)
					mapping[wireModel] = otherModel
					mapping[grokComposerImageBridgeVisionModel] = otherModel
					mapping["grok-imagine"] = "grok-imagine-image-quality"
					mapping["grok-imagine-image-quality"] = "grok-imagine-image"
					response := t16GrokHTTPResponse(surface.contentType, surface.success)
					switch signal {
					case "http 429":
						response = t16GrokHTTPResponse("application/json", `{"error":{"message":"fixture-only rate limit"}}`)
						response.StatusCode = http.StatusTooManyRequests
					case "exhausted success headers":
						response.Header.Set("x-ratelimit-limit-requests", "10")
						response.Header.Set("x-ratelimit-remaining-requests", "0")
						response.Header.Set("x-ratelimit-reset-requests", "20m")
					case "sse 429":
						response = t16GrokHTTPResponse("text/event-stream", "data: {\"type\":\"error\",\"error\":{\"code\":\"rate_limit_exceeded\",\"message\":\"fixture-only rate limit\"}}\n\n")
					}
					upstream := &httpUpstreamRecorder{resp: response}
					c, _ := t16GrokContext(surface.path)
					err := surface.forward(t16GrokOAuthService(upstream, account), c, account)
					require.Len(t, upstream.requests, 1, "dispatch failed: %v", err)
					require.Contains(t, upstream.lastReq.URL.Path, surface.endpoint)
					require.Equal(t, surface.model, gjson.GetBytes(upstream.lastBody, "model").String())
					if signal == "exhausted success headers" {
						require.NoError(t, err)
					} else {
						var failure *UpstreamFailoverError
						require.ErrorAs(t, err, &failure)
						require.Equal(t, http.StatusTooManyRequests, failure.StatusCode)
					}

					sibling := ac13TeamGatewayAccount(5821, "synthetic-sibling-token", team, 2)
					sibling.Credentials["model_mapping"] = map[string]any{surface.clientModel: surface.model}
					now := time.Now()
					require.True(t, isGrokTeamModelRateLimited(sibling, surface.clientModel, now), "sibling must skip the model the request actually sent")
					require.False(t, isGrokTeamModelRateLimited(sibling, otherModel, now))
					if signal == "exhausted success headers" {
						require.True(t, isGrokTeamModelRateLimited(sibling, surface.clientModel, now.Add(19*time.Minute)))
						require.False(t, isGrokTeamModelRateLimited(sibling, surface.clientModel, now.Add(21*time.Minute)))
					}
				})
			}
		})
	}
}
