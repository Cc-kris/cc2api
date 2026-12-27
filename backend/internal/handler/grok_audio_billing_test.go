//go:build unit

package handler

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestIsExpectedGrokRealtimeClose(t *testing.T) {
	for _, status := range []coderws.StatusCode{
		coderws.StatusNormalClosure,
		coderws.StatusGoingAway,
		coderws.StatusNoStatusRcvd,
		coderws.StatusAbnormalClosure,
	} {
		if !isExpectedGrokRealtimeClose(coderws.CloseError{Code: status}) {
			t.Fatalf("status %v should be treated as an expected session close", status)
		}
	}
	if isExpectedGrokRealtimeClose(coderws.CloseError{Code: coderws.StatusPolicyViolation}) {
		t.Fatal("policy violations must not be treated as billable normal closes")
	}
}

func TestGrokRealtimeBillingResultRequiresObservedAudio(t *testing.T) {
	if grokRealtimeBillingResult("grok-voice-latest", time.Second, false) != nil {
		t.Fatal("a session without observed audio must not be billed")
	}
	if grokRealtimeBillingResult("grok-voice-latest", 0, true) != nil {
		t.Fatal("zero-duration sessions must not be billed")
	}
}

func TestGrokRealtimeBillingResultUsesForcedUniqueID(t *testing.T) {
	first := grokRealtimeBillingResult("grok-voice-latest", 90*time.Second, true)
	second := grokRealtimeBillingResult("grok-voice-latest", 90*time.Second, true)
	if first == nil || second == nil {
		t.Fatal("observed audio sessions should be billable")
	}
	if first.RequestID == "" || !strings.HasPrefix(first.RequestID, "grok_realtime:") {
		t.Fatalf("unexpected billing request ID %q", first.RequestID)
	}
	if first.ForcedBillingRequestID != first.RequestID {
		t.Fatalf("expected ForcedBillingRequestID %q to match RequestID %q", first.ForcedBillingRequestID, first.RequestID)
	}
	if first.RequestID == second.RequestID {
		t.Fatal("independent realtime connections must not share a billing request ID")
	}
	if first.AudioUsage == nil || first.AudioUsage.Mode != "realtime" || first.AudioUsage.DurationOrUnits != 1.5 {
		t.Fatalf("unexpected audio usage: %#v", first.AudioUsage)
	}
}

func TestGrokRealtimeBillingResultConcurrentSessionsGetDistinctIDs(t *testing.T) {
	const sessions = 8
	ids := make([]string, sessions)
	var wg sync.WaitGroup
	for i := 0; i < sessions; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			res := grokRealtimeBillingResult("grok-voice-latest", time.Minute, true)
			ids[idx] = res.RequestID
		}(i)
	}
	wg.Wait()

	seen := make(map[string]struct{}, sessions)
	for _, id := range ids {
		require.True(t, strings.HasPrefix(id, "grok_realtime:"))
		require.NotContains(t, seen, id, "concurrent realtime sessions must get distinct billing request IDs")
		seen[id] = struct{}{}
	}
}

func TestGrokVoiceTTSContentModerationBlocksAndLogsNoBody(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const (
		moderationHost = "grok-tts-moderation.invalid"
		secretPhrase   = "blocked-tts-secret-phrase-xyz"
	)
	var (
		mu              sync.Mutex
		moderationCalls []string
	)
	moderationClient := &http.Client{
		Transport: moderationWSFixtureTransport(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, moderationHost, req.URL.Host)
			raw, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			mu.Lock()
			moderationCalls = append(moderationCalls, string(raw))
			mu.Unlock()
			flagged := strings.Contains(string(raw), secretPhrase)
			respBody := `{"results":[{"category_scores":{"sexual":0.01}}]}`
			if flagged {
				respBody = `{"results":[{"category_scores":{"sexual":0.95}}]}`
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(respBody)),
			}, nil
		}),
	}

	modCfg := service.ContentModerationConfig{
		Enabled:      true,
		Mode:         service.ContentModerationModePreBlock,
		BaseURL:      "https://" + moderationHost,
		Model:        "omni-moderation-latest",
		APIKeys:      []string{"sk-mod-fixture"},
		SampleRate:   100,
		AllGroups:    true,
		BlockMessage: "tts input blocked by moderation",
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
		ID: 9511, Name: "grok-tts-mod", Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"api_key": "synthetic"},
	}}}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	gateway := service.NewOpenAIGatewayService(
		accounts, nil, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billing, upstream,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
	)
	h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing, &service.APIKeyService{}, nil, nil, nil, cfg)
	h.contentModerationService = moderationSvc

	core, logs := observer.New(zap.DebugLevel)
	obsLogger := zap.New(core)

	groupID := int64(8310)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/tts", strings.NewReader(`{"input":"`+secretPhrase+`"}`))
	c.Request = c.Request.WithContext(logger.IntoContext(c.Request.Context(), obsLogger))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
		ID: 8311, GroupID: &groupID,
		User:  &service.User{ID: 8312, Status: service.StatusActive},
		Group: &service.Group{ID: groupID, Platform: service.PlatformGrok, Status: service.StatusActive, RateMultiplier: 1},
	})
	c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 8312, Concurrency: 1})

	h.GrokVoice(c, "tts")

	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	require.Equal(t, "content_policy_violation", gjson.Get(rec.Body.String(), "error.type").String())
	require.Equal(t, "tts input blocked by moderation", gjson.Get(rec.Body.String(), "error.message").String())
	require.Empty(t, upstream.requests, "blocked TTS request must not reach upstream")
	require.Len(t, moderationCalls, 1)
	require.Contains(t, moderationCalls[0], secretPhrase)

	for _, entry := range logs.All() {
		require.NotContains(t, entry.Message, secretPhrase)
		for _, field := range entry.Context {
			require.NotContains(t, field.String, secretPhrase, "TTS body must never be logged")
		}
	}
}
