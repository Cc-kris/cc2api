package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGrokWebSearchAndXSearchContentModerationAndPlatformGate(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const moderationHost = "grok-search-moderation.invalid"
	var (
		mu              sync.Mutex
		moderationCalls []string
	)
	moderationClient := &http.Client{Transport: moderationWSFixtureTransport(func(r *http.Request) (*http.Response, error) {
		if r.Body != nil {
			defer func() { _ = r.Body.Close() }()
		}
		if r.URL.Scheme != "https" || r.URL.Host != moderationHost || r.Method != http.MethodPost || r.URL.Path != "/v1/moderations" {
			return nil, fmt.Errorf("unexpected moderation request: %s %s", r.Method, r.URL.Redacted())
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		mu.Lock()
		moderationCalls = append(moderationCalls, string(raw))
		mu.Unlock()
		rec := httptest.NewRecorder()
		if strings.Contains(string(raw), "blocked-query-marker") {
			_, _ = rec.WriteString(`{"results":[{"category_scores":{"sexual":0.95}}]}`)
		} else {
			_, _ = rec.WriteString(`{"results":[{"category_scores":{"sexual":0.01}}]}`)
		}
		resp := rec.Result()
		resp.Request = r
		return resp, nil
	})}

	modCfg := &service.ContentModerationConfig{
		Enabled:      true,
		Mode:         service.ContentModerationModePreBlock,
		BaseURL:      "https://" + moderationHost,
		Model:        "omni-moderation-latest",
		APIKeys:      []string{"sk-mod-fixture"},
		SampleRate:   100,
		AllGroups:    true,
		BlockMessage: "search query blocked by moderation",
	}
	rawModCfg, err := json.Marshal(modCfg)
	require.NoError(t, err)

	modRepo := &contentModerationHandlerTestRepo{}
	settingRepo := &contentModerationHandlerSettingRepo{values: map[string]string{
		service.SettingKeyRiskControlEnabled:      "true",
		service.SettingKeyContentModerationConfig: string(rawModCfg),
	}}
	moderationSvc := service.NewContentModerationServiceWithHTTPClient(
		settingRepo, modRepo, nil, nil, nil, nil, nil, nil, moderationClient,
	)

	cfg := &config.Config{RunMode: config.RunModeSimple}
	upstream := &grokStandaloneFakeUpstream{}
	accounts := &openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{{
		ID: 9411, Name: "grok-search-mod", Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"api_key": "synthetic"},
	}}}
	records := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 4)}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	gateway := service.NewOpenAIGatewayService(
		accounts, records, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billing, upstream,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
	)
	concurrency := &concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	}
	h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(concurrency), billing, &service.APIKeyService{}, nil, nil, nil, cfg)
	h.contentModerationService = moderationSvc

	price := decimal.NewFromInt(10)
	invoke := func(path, platform, query string) *httptest.ResponseRecorder {
		groupID := int64(8210)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"query":"`+query+`","max_results":1}`))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
			ID: 8211, GroupID: &groupID,
			User: &service.User{ID: 8212, Status: service.StatusActive},
			Group: &service.Group{
				ID: groupID, Platform: platform, Status: service.StatusActive,
				RateMultiplier: 1.5, SearchPricePer1K: &price,
			},
		})
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 8212, Concurrency: 1})
		h.XSearch(c)
		return w
	}

	// Non-Grok groups are rejected with 404 before moderation or upstream dispatch.
	for _, platform := range []string{service.PlatformOpenAI, service.PlatformAnthropic} {
		for _, path := range []string{"/v1/web_search", "/v1/x_search"} {
			rec := invoke(path, platform, "benign query")
			require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
		}
	}
	require.Empty(t, moderationCalls)
	require.Empty(t, upstream.requests)

	// Blocked queries on /v1/web_search and /v1/x_search fail before upstream dispatch with zero usage.
	for _, path := range []string{"/v1/web_search", "/v1/x_search"} {
		rec := invoke(path, service.PlatformGrok, "blocked-query-marker")
		require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		require.Equal(t, "content_policy_violation", gjson.Get(rec.Body.String(), "error.type").String())
		require.Equal(t, "search query blocked by moderation", gjson.Get(rec.Body.String(), "error.message").String())
	}
	require.Len(t, moderationCalls, 2)
	require.Empty(t, upstream.requests, "moderation-blocked search must never reach upstream")
	select {
	case log := <-records.created:
		t.Fatalf("blocked search must not record usage, got %+v", log)
	default:
	}

	// Allowed /v1/web_search query passes moderation and returns structured search results.
	allowedRec := invoke("/v1/web_search", service.PlatformGrok, "allowed weather query")
	require.Equal(t, http.StatusOK, allowedRec.Code, allowedRec.Body.String())
	require.Equal(t, "allowed weather query", gjson.Get(allowedRec.Body.String(), "query").String())
	require.Equal(t, "grok-native", gjson.Get(allowedRec.Body.String(), "provider").String())
	require.Len(t, upstream.requests, 1)
	select {
	case usage := <-records.created:
		require.Equal(t, "/v1/web_search", *usage.InboundEndpoint)
		require.InDelta(t, 0.015, usage.ActualCost, 1e-12)
	default:
		t.Fatal("allowed /v1/web_search must record usage")
	}
}
