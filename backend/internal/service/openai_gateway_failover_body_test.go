package service

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type panicOnReadCloser struct{}

func (panicOnReadCloser) Read(_ []byte) (int, error) {
	panic("response body should not be reread")
}

func (panicOnReadCloser) Close() error { return nil }

func TestOpenAIGatewayService_FailoverSideEffectsReusesCachedBody(t *testing.T) {
	repo := &openAI429ModelRateLimitRepo{}
	rateLimits := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
	svc := &OpenAIGatewayService{rateLimitService: rateLimits}
	rateLimits.SetAccountRuntimeBlocker(svc)

	resp := &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header: http.Header{
			"X-Codex-Primary-Used-Percent":        {"100"},
			"X-Codex-Primary-Reset-After-Seconds": {"3600"},
			"X-Codex-Primary-Window-Minutes":      {"300"},
		},
		Body: panicOnReadCloser{},
	}
	account := &Account{ID: 615, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	cachedBody := []byte(`{"error":{"type":"rate_limit_error","code":"rate_limit_exceeded"}}`)

	require.NotPanics(t, func() {
		svc.handleFailoverSideEffects(t.Context(), resp, account, cachedBody, "gpt-5.4")
	})
	require.True(t, svc.isOpenAIAccountRuntimeBlocked(account))
	require.Equal(t, 1, repo.rateLimitCalls)
}

func TestOpenAIGatewayService_ForwardRebuildsBodyAcrossAccountFailover(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		clientModel = "fixture-client-model"
		mappedA     = "fixture-mapped-a"
		mappedB     = "fixture-mapped-b"
		untouched   = `{ "integer" : 9007199254740993, "decimal": 1.2300e-4, "escaped": "fixture/value" }`
		firstURL    = "https://first.example.invalid/v1"
		secondURL   = "https://second.example.invalid/v1"
	)

	for _, shape := range []struct{ name, extra string }{
		{name: "deferred text input"},
		{name: "full decode with tools field", extra: `, "tools": []`}, // Presence of tools disables deferred decoding.
	} {
		t.Run(shape.name, func(t *testing.T) {
			for _, tc := range []struct {
				name                string
				firstMap, nextMap   string // Empty means the account does not configure a mapping.
				wantFirst, wantNext string
			}{
				{name: "same mapped model", firstMap: mappedA, nextMap: mappedA, wantFirst: mappedA, wantNext: mappedA},
				{name: "mapping to mapping", firstMap: mappedA, nextMap: mappedB, wantFirst: mappedA, wantNext: mappedB},
				{name: "mapping to none", firstMap: mappedA, wantFirst: mappedA, wantNext: clientModel},
				{name: "none to mapping", nextMap: mappedB, wantFirst: clientModel, wantNext: mappedB},
			} {
				t.Run(tc.name, func(t *testing.T) {
					bodyForModel := func(model string) []byte {
						return []byte(fmt.Sprintf(`{ "model" : %q, "stream": false, "instructions":"fixture instructions", "input":"hello", "fixture_opaque" : %s%s }`, model, untouched, shape.extra))
					}
					newAccount := func(id int64, baseURL, mapped, key string) *Account {
						credentials := map[string]any{"api_key": key, "base_url": baseURL}
						if mapped != "" {
							credentials["model_mapping"] = map[string]any{clientModel: mapped}
						}
						return &Account{ID: id, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
							Concurrency: 1, Status: StatusActive, Schedulable: true, Credentials: credentials}
					}

					body := bodyForModel(clientModel)
					original := bytes.Clone(body)
					writer := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(writer)
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
					c.Request.Header.Set("Content-Type", "application/json")
					SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
					const failBody = `{"error":{"type":"rate_limit_error","message":"fixture rate limit"}}`
					upstream := &httpUpstreamRecorder{responses: []*http.Response{
						{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Content-Type": {"application/json"}, "X-Request-Id": {"fixture-failed-request"}}, Body: io.NopCloser(strings.NewReader(failBody))},
						{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}, "X-Request-Id": {"fixture-accepted-request"}},
							Body: io.NopCloser(strings.NewReader(fmt.Sprintf(`{"id":"resp_fixture","object":"response","status":"completed","model":%q,"output":[],"usage":{"input_tokens":17,"output_tokens":5,"input_tokens_details":{"cached_tokens":3}}}`, tc.wantNext)))},
					}}
					svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
					first := newAccount(601, firstURL, tc.firstMap, "fixture-key-first")
					second := newAccount(602, secondURL, tc.nextMap, "fixture-key-second")

					staleFirst := map[string]any{"model": "fixture-wrong-model", "stream": true, "input": "fixture unrelated input"}
					c.Set(OpenAIParsedRequestBodyKey, staleFirst)
					result, err := svc.Forward(c.Request.Context(), c, first, body)
					var failover *UpstreamFailoverError
					require.ErrorAs(t, err, &failover)
					require.Nil(t, result)
					require.Equal(t, http.StatusTooManyRequests, failover.StatusCode)
					require.JSONEq(t, failBody, string(failover.ResponseBody))
					require.False(t, c.Writer.Written(), "the handler must still be able to try another account")
					require.Len(t, upstream.bodies, 1)
					require.Equal(t, bodyForModel(tc.wantFirst), upstream.bodies[0])
					require.Equal(t, original, body, "the failed attempt must not mutate caller bytes")
					require.Equal(t, map[string]any{"model": "fixture-wrong-model", "stream": true, "input": "fixture unrelated input"}, staleFirst)
					_, retained := c.Get(OpenAIParsedRequestBodyKey)
					require.False(t, retained, "the rejected attempt must release its decoded graph before account selection resumes")

					// Simulate a retained map from an earlier attempt under the current Gin key.
					staleNext := map[string]any{"model": tc.wantFirst, "stream": true, "input": "fixture previous attempt input"}
					c.Set(OpenAIParsedRequestBodyKey, staleNext)
					result, err = svc.Forward(c.Request.Context(), c, second, body)
					require.NoError(t, err)
					require.NotNil(t, result)
					require.Len(t, upstream.bodies, 2)
					require.Equal(t, bodyForModel(tc.wantFirst), upstream.bodies[0], "the accepted attempt must not alter the first wire body")
					require.Equal(t, bodyForModel(tc.wantNext), upstream.bodies[1], "only the model may differ from the original bytes")
					require.Equal(t, original, body, "the accepted attempt must not mutate caller bytes")
					require.Equal(t, map[string]any{"model": tc.wantFirst, "stream": true, "input": "fixture previous attempt input"}, staleNext)
					_, cached := c.Get(OpenAIParsedRequestBodyKey)
					require.False(t, cached, "the accepted attempt releases the parsed request map")
					require.Len(t, upstream.requests, 2)
					require.Equal(t, firstURL+"/responses", upstream.requests[0].URL.String())
					require.Equal(t, secondURL+"/responses", upstream.requests[1].URL.String())
					require.Equal(t, "Bearer fixture-key-first", upstream.requests[0].Header.Get("Authorization"))
					require.Equal(t, "Bearer fixture-key-second", upstream.requests[1].Header.Get("Authorization"))
					require.Equal(t, http.StatusOK, writer.Code)
					require.Equal(t, clientModel, result.Model)
					require.Equal(t, tc.wantNext, result.UpstreamModel)
					require.False(t, result.Stream)
					require.Equal(t, "fixture-accepted-request", result.RequestID)
					require.Equal(t, OpenAIUsage{InputTokens: 17, OutputTokens: 5, CacheReadInputTokens: 3}, result.Usage)
				})
			}
		})
	}
}
