//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/websearch"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type messagesWebSearchRecorder struct {
	requests []websearch.SearchRequest
	result   websearch.SearchResult
}

func (r *messagesWebSearchRecorder) SearchWithBestProvider(_ context.Context, req websearch.SearchRequest) (*websearch.SearchResponse, string, error) {
	r.requests = append(r.requests, req)
	return &websearch.SearchResponse{Query: req.Query, Results: []websearch.SearchResult{r.result}}, "fixture-search", nil
}

func TestGatewayService_Forward_AnthropicAPIKeyWebSearchMixedToolsPassthrough(t *testing.T) {
	previous, _ := webSearchEmulationCache.Load().(*cachedWebSearchEmulationConfig)
	t.Cleanup(func() { webSearchEmulationCache.Store(previous) })
	clearGlobalWebSearchConfig()

	const (
		model         = "claude-sonnet-4-6"
		modelBase     = "https://model.example.invalid"
		fixtureAPIKey = "fixture-anthropic-api-key"
		body          = `{"model":"` + model + `","max_tokens":256,"messages":[{"role":"user","content":[{"type":"text","text":"fixture search query"}]}],"tools":[{"type":"web_search_20250305","name":"web_search","max_uses":1},{"name":"get_weather","description":"fixture tool","input_schema":{"type":"object","properties":{}}}]}`
		modelResponse = `{"id":"fixture-model-message","type":"message","role":"assistant","model":"` + model + `","content":[{"type":"text","text":"fixture model response"}],"stop_reason":"end_turn","usage":{"input_tokens":17,"output_tokens":5}}`
	)

	groupID := int64(42)
	channel := &Channel{
		ID:     10,
		Status: StatusActive,
		FeaturesConfig: map[string]any{
			featureKeyWebSearchEmulation: map[string]any{PlatformAnthropic: true},
		},
	}
	account := &Account{
		ID: 25, Platform: PlatformAnthropic, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": fixtureAPIKey, "base_url": modelBase},
		Extra:       map[string]any{featureKeyWebSearchEmulation: WebSearchModeEnabled},
	}
	search := &messagesWebSearchRecorder{result: websearch.SearchResult{URL: "https://result.example.invalid", Title: "t", Snippet: "s"}}
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}, "X-Request-Id": {"fixture-model-request"}},
		Body:       io.NopCloser(strings.NewReader(modelResponse)),
	}}
	cfg := &config.Config{}
	svc := &GatewayService{
		cfg:                  cfg,
		responseHeaderFilter: compileResponseHeaderFilter(cfg),
		settingService:       newSettingServiceForWebSearchTest(true),
		channelService:       newChannelServiceWithCache(groupID, channel),
		webSearchSearcher:    search,
		httpUpstream:         upstream,
		rateLimitService:     &RateLimitService{},
	}

	parsed, err := ParseGatewayRequest([]byte(body), PlatformAnthropic)
	require.NoError(t, err)
	parsed.GroupID = &groupID
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	c.Request.Header.Set("anthropic-version", "2023-06-01")

	result, err := svc.Forward(c.Request.Context(), c, account, parsed)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Empty(t, search.requests)
	require.Len(t, upstream.requests, 1)
	require.JSONEq(t, body, string(upstream.lastBody))
	require.JSONEq(t, modelResponse, rec.Body.String())
}

func TestGatewayService_Forward_AnthropicAPIKeyWebSearchEmulation(t *testing.T) {
	// The settings cache is process-wide; keep the fixture cases serial.
	previous, _ := webSearchEmulationCache.Load().(*cachedWebSearchEmulationConfig)
	t.Cleanup(func() { webSearchEmulationCache.Store(previous) })

	const (
		model          = "claude-sonnet-4-6"
		query          = "fixture search query"
		modelBase      = "https://model.example.invalid"
		resultURL      = "https://result.example.invalid/article"
		resultTitle    = "Fixture result title"
		resultSnippet  = "Fixture result snippet"
		fixtureAPIKey  = "fixture-anthropic-api-key"
		modelRequestID = "fixture-model-request"
		body           = `{"model":"` + model + `","max_tokens":256,"messages":[{"role":"user","content":[{"type":"text","text":"` + query + `"}]}],"tools":[{"type":"web_search_20250305","name":"web_search","max_uses":1}]}`
		modelResponse  = `{"id":"fixture-model-message","type":"message","role":"assistant","model":"` + model + `","content":[{"type":"text","text":"fixture model response"}],"stop_reason":"end_turn","usage":{"input_tokens":17,"output_tokens":5}}`
	)

	cases := []struct {
		name       string
		mode       string // Empty means the inherited setting is omitted from Extra.
		global     bool
		channel    bool
		wantSearch bool
	}{
		{"enabled overrides channel off", WebSearchModeEnabled, true, false, true},
		{"enabled with channel on", WebSearchModeEnabled, true, true, true},
		{"disabled overrides channel on", WebSearchModeDisabled, true, true, false},
		{"disabled with channel off", WebSearchModeDisabled, true, false, false},
		{"inherit uses channel on", "", true, true, true},
		{"inherit uses channel off", "", true, false, false},
		{"global off overrides enabled", WebSearchModeEnabled, false, true, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearGlobalWebSearchConfig() // Load the case's global setting from the mock repository.
			groupID := int64(42)
			channel := &Channel{
				ID:     10,
				Status: StatusActive,
				FeaturesConfig: map[string]any{
					featureKeyWebSearchEmulation: map[string]any{PlatformAnthropic: tc.channel},
				},
			}
			account := &Account{
				ID: 25, Platform: PlatformAnthropic, Type: AccountTypeAPIKey,
				Credentials: map[string]any{"api_key": fixtureAPIKey, "base_url": modelBase},
				Extra:       map[string]any{},
			}
			if tc.mode != "" {
				account.Extra[featureKeyWebSearchEmulation] = tc.mode
			}

			search := &messagesWebSearchRecorder{result: websearch.SearchResult{
				URL: resultURL, Title: resultTitle, Snippet: resultSnippet,
			}}
			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header: http.Header{
					"Content-Type": {"application/json"},
					"X-Request-Id": {modelRequestID},
				},
				Body: io.NopCloser(strings.NewReader(modelResponse)),
			}}
			cfg := &config.Config{}
			svc := &GatewayService{
				cfg:                  cfg,
				responseHeaderFilter: compileResponseHeaderFilter(cfg),
				settingService:       newSettingServiceForWebSearchTest(tc.global),
				channelService:       newChannelServiceWithCache(groupID, channel),
				webSearchSearcher:    search,
				httpUpstream:         upstream,
				rateLimitService:     &RateLimitService{},
			}

			parsed, err := ParseGatewayRequest([]byte(body), PlatformAnthropic)
			require.NoError(t, err)
			parsed.GroupID = &groupID
			accepted := 0
			parsed.OnUpstreamAccepted = func() { accepted++ }
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
			c.Request.Header.Set("anthropic-version", "2023-06-01")

			result, err := svc.Forward(c.Request.Context(), c, account, parsed)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, model, result.Model)
			require.Equal(t, 1, accepted)
			require.Equal(t, http.StatusOK, rec.Code)
			require.Contains(t, rec.Header().Get("Content-Type"), "application/json")
			require.NotContains(t, rec.Body.String(), fixtureAPIKey)

			if tc.wantSearch {
				require.Equal(t, []websearch.SearchRequest{{Query: query, MaxResults: 5}}, search.requests)
				require.Empty(t, upstream.requests)
				reply := gjson.ParseBytes(rec.Body.Bytes())
				require.Equal(t, "message", reply.Get("type").String())
				require.Equal(t, "assistant", reply.Get("role").String())
				require.Equal(t, model, reply.Get("model").String())
				require.Equal(t, "end_turn", reply.Get("stop_reason").String())
				blocks := reply.Get("content").Array()
				require.Len(t, blocks, 3)
				require.Equal(t, "server_tool_use", blocks[0].Get("type").String())
				require.Equal(t, "web_search", blocks[0].Get("name").String())
				require.Equal(t, query, blocks[0].Get("input.query").String())
				toolID := blocks[0].Get("id").String()
				require.NotEmpty(t, toolID)
				require.Equal(t, "web_search_tool_result", blocks[1].Get("type").String())
				require.Equal(t, toolID, blocks[1].Get("tool_use_id").String())
				require.JSONEq(t, `[{"type":"web_search_result","url":"`+resultURL+`","title":"`+resultTitle+`","page_content":"`+resultSnippet+`"}]`, blocks[1].Get("content").Raw)
				require.Equal(t, "text", blocks[2].Get("type").String())
				require.Contains(t, blocks[2].Get("text").String(), resultTitle)
				return
			}

			require.Empty(t, search.requests)
			require.Len(t, upstream.requests, 1)
			require.Equal(t, http.MethodPost, upstream.lastReq.Method)
			require.Equal(t, modelBase+"/v1/messages?beta=true", upstream.lastReq.URL.String())
			require.Equal(t, fixtureAPIKey, getHeaderRaw(upstream.lastReq.Header, "x-api-key"))
			require.JSONEq(t, body, string(upstream.lastBody))
			require.JSONEq(t, modelResponse, rec.Body.String())
			require.Equal(t, modelRequestID, result.RequestID)
			require.Equal(t, ClaudeUsage{InputTokens: 17, OutputTokens: 5}, result.Usage)
		})
	}
}
