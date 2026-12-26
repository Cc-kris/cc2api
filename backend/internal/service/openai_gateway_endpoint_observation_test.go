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
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// AC207/AC208 endpoint observation. Every upstream here is an in-process fake
// that returns scripted responses or errors. No socket is opened, and all
// credentials, hosts and bodies are synthetic.

type endpointObsStep struct {
	resp *http.Response
	err  error
}

type endpointObsUpstream struct {
	steps []endpointObsStep
	calls int
}

func (u *endpointObsUpstream) Do(_ *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.calls++
	if len(u.steps) == 0 {
		return nil, errors.New("endpoint observation fake: no scripted step")
	}
	step := u.steps[0]
	u.steps = u.steps[1:]
	return step.resp, step.err
}

func (u *endpointObsUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

func endpointObsResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func endpointObsService(upstream *endpointObsUpstream) *OpenAIGatewayService {
	cfg := &config.Config{Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}}
	return &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
}

func endpointObsAccount(id int64, platform string, mode openai_compat.ResponsesSupportMode, baseURL string) *Account {
	return &Account{
		ID:          id,
		Name:        "endpoint-observation-synthetic",
		Platform:    platform,
		Type:        AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-synthetic", "base_url": baseURL},
		Extra:       map[string]any{openai_compat.ExtraKeyResponsesMode: string(mode)},
	}
}

// endpointObsContext returns one Gin context. Failover tests reuse it across
// attempts, as the handler does.
func endpointObsContext() *gin.Context {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	return c
}

const (
	endpointObsChatBody      = `{"model":"gpt-5.4","messages":[{"role":"user","content":"endpoint observation synthetic"}]}`
	endpointObsAnthropicBody = `{"model":"gpt-5.4","max_tokens":16,"messages":[{"role":"user","content":"endpoint observation synthetic"}]}`
	endpointObsUpstreamErr   = "synthetic transport failure"
)

// The thinking prep runs before the endpoint clear was moved to the top. Here
// it fails on an account switch, so the previous attempt's endpoint must not
// survive the early return.
func TestAC208AnthropicEarlyReturnDropsPreviousAttemptEndpoint(t *testing.T) {
	c := endpointObsContext()
	SetActualOpenAIUpstreamEndpoint(c, "/v1/responses")
	c.Set(messagesThinkingAccountKey, messagesThinkingAccountState{id: 9900})
	upstream := &endpointObsUpstream{}
	svc := endpointObsService(upstream)
	account := endpointObsAccount(9901, PlatformGrok, openai_compat.ResponsesSupportModeAuto, "https://grok.example.test")

	result, err := svc.ForwardAsAnthropic(context.Background(), c, account, []byte("{not json"), "", "")

	require.Error(t, err)
	require.Nil(t, result)
	require.Zero(t, upstream.calls, "early return must fail before any send")
	require.Empty(t, GetActualOpenAIUpstreamEndpoint(c))
}

// One gin context spans two attempts. The first attempt sends Chat→Responses and
// gets a 503. The second attempt is raw Chat with a transport error and no
// ForwardResult. Each attempt must record its own endpoint.
func TestAC208SameContextRawChatAttemptRecordsItsOwnEndpoint(t *testing.T) {
	c := endpointObsContext()
	upstream := &endpointObsUpstream{steps: []endpointObsStep{
		{resp: endpointObsResponse(http.StatusServiceUnavailable, `{"error":{"message":"synthetic unavailable"}}`)},
	}}
	svc := endpointObsService(upstream)
	first := endpointObsAccount(9902, PlatformOpenAI, openai_compat.ResponsesSupportModeForceResponses, "https://responses.example.test")

	_, err := svc.ForwardAsChatCompletions(context.Background(), c, first, []byte(endpointObsChatBody), "", "")
	require.Error(t, err)
	require.Equal(t, 1, upstream.calls)
	require.Equal(t, "/v1/responses", GetActualOpenAIUpstreamEndpoint(c))

	upstream.steps = []endpointObsStep{{err: errors.New(endpointObsUpstreamErr)}}
	second := endpointObsAccount(9903, PlatformOpenAI, openai_compat.ResponsesSupportModeForceChatCompletions, "https://chat.example.test")

	result, err := svc.ForwardAsChatCompletions(context.Background(), c, second, []byte(endpointObsChatBody), "", "")
	require.Error(t, err)
	require.Nil(t, result, "transport failure returns no ForwardResult")
	require.Equal(t, 2, upstream.calls)
	require.Equal(t, "/v1/chat/completions", GetActualOpenAIUpstreamEndpoint(c))
}

// A raw Chat 503 is a sent request, so its endpoint is recorded with no ForwardResult.
func TestAC207RawChat503RecordsChatEndpointWithoutResult(t *testing.T) {
	c := endpointObsContext()
	upstream := &endpointObsUpstream{steps: []endpointObsStep{
		{resp: endpointObsResponse(http.StatusServiceUnavailable, `{"error":{"message":"synthetic unavailable"}}`)},
	}}
	svc := endpointObsService(upstream)
	account := endpointObsAccount(9904, PlatformOpenAI, openai_compat.ResponsesSupportModeForceChatCompletions, "https://chat.example.test")

	result, err := svc.ForwardAsChatCompletions(context.Background(), c, account, []byte(endpointObsChatBody), "", "")
	require.Error(t, err)
	require.Nil(t, result)
	require.Equal(t, 1, upstream.calls)
	require.Equal(t, "/v1/chat/completions", GetActualOpenAIUpstreamEndpoint(c))
}

// A base URL that fails validation stops the raw Chat route before any send.
// The endpoint from a previous attempt must not be reported as this attempt's
// endpoint, and no endpoint may be guessed.
func TestAC207PreSendFailureDoesNotGuessRawChatEndpoint(t *testing.T) {
	c := endpointObsContext()
	SetActualOpenAIUpstreamEndpoint(c, "/v1/responses")
	upstream := &endpointObsUpstream{}
	svc := endpointObsService(upstream)
	account := endpointObsAccount(9905, PlatformOpenAI, openai_compat.ResponsesSupportModeForceChatCompletions, "http://[bad")

	result, err := svc.ForwardAsChatCompletions(context.Background(), c, account, []byte(endpointObsChatBody), "", "")
	require.Error(t, err)
	require.Nil(t, result)
	require.Zero(t, upstream.calls)
	require.Empty(t, GetActualOpenAIUpstreamEndpoint(c))
}

// Messages through the raw Chat bridge records /v1/chat/completions at send,
// even after a transport error with no ForwardResult.
func TestAC208AnthropicRawBridgeTransportErrorRecordsChatEndpoint(t *testing.T) {
	c := endpointObsContext()
	SetActualOpenAIUpstreamEndpoint(c, "/v1/responses")
	upstream := &endpointObsUpstream{steps: []endpointObsStep{{err: errors.New(endpointObsUpstreamErr)}}}
	svc := endpointObsService(upstream)
	account := endpointObsAccount(9906, PlatformZhipu, openai_compat.ResponsesSupportModeAuto, "https://zhipu.example.test")

	result, err := svc.ForwardAsAnthropic(context.Background(), c, account, []byte(endpointObsAnthropicBody), "", "")
	require.Error(t, err)
	require.Nil(t, result)
	require.Equal(t, 1, upstream.calls)
	require.Equal(t, "/v1/chat/completions", GetActualOpenAIUpstreamEndpoint(c))
}

// The Messages→Responses route does not inherit a Chat endpoint from an earlier
// attempt, so the value stays empty and the handler falls back to its order.
func TestAC208AnthropicResponsesRouteDoesNotInheritChatEndpoint(t *testing.T) {
	c := endpointObsContext()
	SetActualOpenAIUpstreamEndpoint(c, "/v1/chat/completions")
	upstream := &endpointObsUpstream{steps: []endpointObsStep{
		{resp: endpointObsResponse(http.StatusServiceUnavailable, `{"error":{"message":"synthetic unavailable"}}`)},
	}}
	svc := endpointObsService(upstream)
	account := endpointObsAccount(9907, PlatformOpenAI, openai_compat.ResponsesSupportModeForceResponses, "https://responses.example.test")

	_, err := svc.ForwardAsAnthropic(context.Background(), c, account, []byte(endpointObsAnthropicBody), "", "")
	require.Error(t, err)
	require.Equal(t, 1, upstream.calls)
	require.Empty(t, GetActualOpenAIUpstreamEndpoint(c))
}
