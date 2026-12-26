package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func newEmbeddingsTestAccount(id int64, baseURL string) *Account {
	return &Account{
		ID:       id,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":  "sk-test",
			"base_url": baseURL,
		},
	}
}

func newEmbeddingsTestContext(body []byte) (*gin.Context, *httptest.ResponseRecorder) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/embeddings", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	return c, rec
}

func embeddingsOKResponse(extraHeader http.Header, body string) *http.Response {
	h := http.Header{"Content-Type": []string{"application/json"}}
	for k, v := range extraHeader {
		h[k] = v
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     h,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestForwardEmbeddings_FirstAccountFailsOverThenSecondSucceeds(t *testing.T) {
	gin.SetMode(gin.TestMode)
	reqBody := []byte(`{"model":"text-embedding-3-small","input":"hi"}`)
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		{
			StatusCode: http.StatusServiceUnavailable,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"overloaded"}}`)),
		},
		embeddingsOKResponse(nil, `{"object":"list","data":[],"usage":{"prompt_tokens":4,"total_tokens":4}}`),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}

	c1, rec1 := newEmbeddingsTestContext(reqBody)
	_, err := svc.ForwardEmbeddings(context.Background(), c1, newEmbeddingsTestAccount(1, "https://api.openai.com"), reqBody, "")
	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Equal(t, http.StatusServiceUnavailable, failoverErr.StatusCode)
	require.Equal(t, 0, rec1.Body.Len(), "failover must not write a client response")

	c2, rec2 := newEmbeddingsTestContext(reqBody)
	result, err := svc.ForwardEmbeddings(context.Background(), c2, newEmbeddingsTestAccount(2, "https://api.openai.com"), reqBody, "")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rec2.Code)
	require.Equal(t, 4, result.Usage.InputTokens)
	require.Len(t, upstream.requests, 2)
}

func TestForwardEmbeddings_ConnectionFailureReturnsBadGateway(t *testing.T) {
	gin.SetMode(gin.TestMode)
	reqBody := []byte(`{"model":"text-embedding-3-small","input":"hi"}`)
	upstream := &httpUpstreamRecorder{err: errors.New("dial tcp: connection refused")}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}

	c, rec := newEmbeddingsTestContext(reqBody)
	result, err := svc.ForwardEmbeddings(context.Background(), c, newEmbeddingsTestAccount(1, "https://api.openai.com"), reqBody, "")
	require.Error(t, err)
	require.Nil(t, result)
	var failoverErr *UpstreamFailoverError
	require.False(t, errors.As(err, &failoverErr), "transport errors are not failover errors")
	require.Equal(t, http.StatusBadGateway, rec.Code)
	require.Contains(t, rec.Body.String(), `"type":"upstream_error"`)
}

// An embeddings model without a price must raise the pricing-unavailable error
// that RecordUsage converts into a logged zero-cost request.
func TestOpenAIEmbeddingsUnpricedModelIsPricingUnavailable(t *testing.T) {
	svc := &OpenAIGatewayService{
		billingService: NewBillingService(&config.Config{}, &PricingService{pricingData: map[string]*LiteLLMModelPricing{}}),
	}
	apiKey := &APIKey{Group: &Group{}}

	_, err := svc.calculateOpenAIRecordUsageTokenCost(context.Background(), apiKey, "nowledge-embedding-unpriced", 1, UsageTokens{InputTokens: 13}, "", false, "")
	require.Error(t, err)
	require.True(t, isUsagePricingUnavailableError(err), err.Error())
}

func TestForwardEmbeddings_UsesAccountProxy(t *testing.T) {
	gin.SetMode(gin.TestMode)
	reqBody := []byte(`{"model":"text-embedding-3-small","input":"hi"}`)
	upstream := &httpUpstreamRecorder{resp: embeddingsOKResponse(nil, `{"object":"list","data":[]}`)}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}

	account := newEmbeddingsTestAccount(7, "https://api.openai.com")
	account.Proxy = &Proxy{Protocol: "http", Host: "10.0.0.5", Port: 3128}

	c, _ := newEmbeddingsTestContext(reqBody)
	_, err := svc.ForwardEmbeddings(context.Background(), c, account, reqBody, "")
	require.NoError(t, err)
	require.Equal(t, "http://10.0.0.5:3128", upstream.lastProxyURL)
}

func TestForwardEmbeddings_PassesUpstreamHeadersAndRequestID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	reqBody := []byte(`{"model":"text-embedding-3-small","input":"hi"}`)
	upstream := &httpUpstreamRecorder{resp: embeddingsOKResponse(
		http.Header{
			"X-Request-Id":         []string{"req-abc"},
			"Openai-Processing-Ms": []string{"12"},
		},
		`{"object":"list","data":[{"index":0,"embedding":[0.1]}]}`,
	)}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}

	c, rec := newEmbeddingsTestContext(reqBody)
	result, err := svc.ForwardEmbeddings(context.Background(), c, newEmbeddingsTestAccount(1, "https://api.openai.com"), reqBody, "")
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, `{"object":"list","data":[{"index":0,"embedding":[0.1]}]}`, rec.Body.String())
	require.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	require.Equal(t, "req-abc", rec.Header().Get("X-Request-Id"))
	// Only allowlisted headers are forwarded; non-allowlisted upstream headers are dropped.
	require.Empty(t, rec.Header().Get("Openai-Processing-Ms"))
	require.Equal(t, "req-abc", result.RequestID)
}
