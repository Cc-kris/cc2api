package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type grokStandaloneFakeUpstream struct {
	requests []string
}

func (s *grokStandaloneFakeUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	// Never sends the request to a real host.
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	s.requests = append(s.requests, string(body))
	callType := "web_search_call"
	if gjson.GetBytes(body, "tools.0.type").String() == "x_search" {
		callType = "x_search_call"
	}
	result := `{"id":"resp_search","object":"response","status":"completed","output":[{"id":"native_search","type":"` + callType + `","status":"completed","action":{"sources":[{"url":"https://example.test/results","title":"Result","snippet":"Matches query"},"https://example.test/another"]}}],"usage":{"input_tokens":300,"output_tokens":20}}`
	contentType := "application/json"
	if gjson.GetBytes(body, "stream").Bool() {
		contentType = "text/event-stream"
		result = `event: response.completed` + "\n" + `data: {"type":"response.completed","response":` + result + "}\n\n"
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {contentType}},
		Body:       io.NopCloser(strings.NewReader(result)),
	}, nil
}

func (s *grokStandaloneFakeUpstream) DoWithTLS(req *http.Request, proxy string, id int64, limit int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return s.Do(req, proxy, id, limit)
}

func TestGrokStandaloneSearchHTTPReturnsResultsAndRecordsFixedUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{RunMode: config.RunModeSimple}
	upstream := &grokStandaloneFakeUpstream{}
	accounts := &openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{{
		ID: 9401, Name: "grok-search", Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"api_key": "synthetic"},
	}}}
	records := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 2)}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	defer billing.Stop()
	gateway := service.NewOpenAIGatewayService(accounts, records, nil, nil, nil, nil, nil, cfg, nil, nil, service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
	concurrency := &concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	}
	h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(concurrency), billing, &service.APIKeyService{}, nil, nil, nil, cfg)
	price := decimal.NewFromInt(10)
	groupID := int64(77)
	for _, tc := range []struct{ path, tool string }{{"/v1/x_search", "x_search"}, {"/v1/web_search", "web_search"}} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(`{"query":"billing example","max_results":1}`))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{ID: 77, GroupID: &groupID, User: &service.User{ID: 55, Status: service.StatusActive}, Group: &service.Group{
			ID: groupID, Platform: service.PlatformGrok, Status: service.StatusActive, RateMultiplier: 2.5, SearchPricePer1K: &price,
		}})
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 55, Concurrency: 1})
		h.XSearch(c)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.Equal(t, "billing example", gjson.Get(w.Body.String(), "query").String())
		require.Equal(t, "grok-native", gjson.Get(w.Body.String(), "provider").String())
		require.JSONEq(t, `[{"url":"https://example.test/results","title":"Result","snippet":"Matches query"}]`, gjson.Get(w.Body.String(), "results").Raw)
		wire := gjson.Parse(upstream.requests[len(upstream.requests)-1])
		require.Equal(t, tc.tool, wire.Get("tools.0.type").String())
		require.Equal(t, tc.tool+"_call.action.sources", wire.Get("include.0").String())
		require.Equal(t, gjson.False, wire.Get("store").Type)
		require.Equal(t, gjson.False, wire.Get("stream").Type)
		require.Contains(t, wire.Get("input").String(), "billing example")
		select {
		case usage := <-records.created:
			require.Equal(t, .01, usage.TotalCost)
			require.Equal(t, .025, usage.ActualCost)
			require.Equal(t, "per_request", *usage.BillingMode)
			require.Equal(t, tc.path, *usage.InboundEndpoint)
			require.Equal(t, EndpointResponses, *usage.UpstreamEndpoint)
		default:
			t.Fatal("no usage recorded")
		}
	}
	require.Len(t, upstream.requests, 2)
}

func TestGrokXSearchRouteIsolatesStructuredRequestFromOrdinaryResponses(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{RunMode: config.RunModeSimple}
	upstream := &grokStandaloneFakeUpstream{}
	accounts := &openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{{
		ID: 9402, Name: "grok-search-iso", Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"api_key": "synthetic"},
	}}}
	records := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 4)}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	defer billing.Stop()
	gateway := service.NewOpenAIGatewayService(accounts, records, nil, nil, nil, nil, nil, cfg, nil, nil, service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
	concurrency := &concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	}
	h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(concurrency), billing, &service.APIKeyService{}, nil, nil, nil, cfg)
	price := decimal.NewFromInt(10)
	groupID := int64(78)
	newCtx := func(path, body string) (*httptest.ResponseRecorder, *gin.Context) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{ID: 78, GroupID: &groupID, User: &service.User{ID: 56, Status: service.StatusActive}, Group: &service.Group{
			ID: groupID, Platform: service.PlatformGrok, Status: service.StatusActive, RateMultiplier: 1, SearchPricePer1K: &price,
		}})
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 56, Concurrency: 1})
		return w, c
	}

	// Explicit route: a client-supplied stream=true is overridden to false, and
	// the upstream receives the structured include.
	w, c := newCtx("/v1/x_search", `{"query":"explicit route","max_results":1,"stream":true}`)
	h.XSearch(c)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.JSONEq(t, `[{"url":"https://example.test/results","title":"Result","snippet":"Matches query"}]`, gjson.Get(w.Body.String(), "results").Raw)
	wire := gjson.Parse(upstream.requests[0])
	require.Equal(t, "x_search_call.action.sources", wire.Get("include.0").String())
	require.Equal(t, gjson.False, wire.Get("stream").Type)
	require.Equal(t, false, wire.Get("stream").Bool())
	require.Equal(t, false, wire.Get("store").Bool())
	require.Contains(t, wire.Get("input").String(), "at most 1 objects")
	require.Contains(t, wire.Get("input").String(), "explicit route")

	// Ordinary Responses route: the same Grok account receives an unmodified
	// stream flag, no structured include, the original input, and no envelope.
	w2, c2 := newCtx("/v1/responses", `{"model":"grok","input":"ordinary prompt","stream":false,"tools":[{"type":"x_search"}]}`)
	h.Responses(c2)
	require.Equal(t, http.StatusOK, w2.Code, w2.Body.String())
	require.Len(t, upstream.requests, 2)
	wire2 := gjson.Parse(upstream.requests[1])
	require.False(t, wire2.Get("stream").Bool(), "ordinary request keeps its own stream flag")
	require.False(t, wire2.Get("include").Exists(), upstream.requests[1])
	require.Equal(t, "ordinary prompt", wire2.Get("input").String())
	require.NotContains(t, wire2.Get("input").String(), "Return only JSON")
	require.NotContains(t, wire2.Get("input").String(), "Return ONLY")
	require.False(t, gjson.Get(w2.Body.String(), "provider").Exists(), w2.Body.String())
	require.False(t, gjson.Get(w2.Body.String(), "query").Exists(), w2.Body.String())

	stream, streamCtx := newCtx("/v1/responses", `{"model":"grok","input":"ordinary stream","stream":true,"tools":[{"type":"x_search"}]}`)
	h.Responses(streamCtx)
	require.Equal(t, http.StatusOK, stream.Code, stream.Body.String())
	require.Contains(t, stream.Header().Get("Content-Type"), "text/event-stream")
	require.Len(t, upstream.requests, 3)
	streamWire := gjson.Parse(upstream.requests[2])
	require.Equal(t, gjson.True, streamWire.Get("stream").Type)
	require.False(t, streamWire.Get("include").Exists())
	require.Equal(t, "ordinary stream", streamWire.Get("input").String())
	streamBody := stream.Body.String()
	require.Equal(t, 1, strings.Count(streamBody, `"type":"response.completed"`))
	require.Contains(t, streamBody, `"type":"x_search_call"`)
	require.NotContains(t, streamBody, `"provider":"grok-native"`)
	require.NotContains(t, streamBody, `"results":[`)
}
