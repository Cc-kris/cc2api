//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type openAIImageRateLimitCall struct {
	accountID int64
	scope     string
	resetAt   time.Time
}

// openAIImageRateLimitRepoStub records image-scope cooldown writes. The fork's
// AccountRepository.SetModelRateLimit has no reason parameter, so only the
// scope and reset window can be asserted here.
type openAIImageRateLimitRepoStub struct {
	mockAccountRepoForGemini
	modelRateLimitCalls []openAIImageRateLimitCall
	modelRateLimitErr   error
}

func (r *openAIImageRateLimitRepoStub) SetModelRateLimit(_ context.Context, id int64, scope string, resetAt time.Time) error {
	r.modelRateLimitCalls = append(r.modelRateLimitCalls, openAIImageRateLimitCall{
		accountID: id,
		scope:     scope,
		resetAt:   resetAt,
	})
	return r.modelRateLimitErr
}

func TestOpenAIGatewayServiceForwardImages_CapabilityLossCoolsImageScope(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &openAIImageRateLimitRepoStub{}
	body := []byte(`{"model":"gpt-image-2","prompt":"draw a cat"}`)
	errorBody := `{"error":{"message":"Tool choice 'image_generation' not found in 'tools' parameter.","param":"tool_choice","type":"invalid_request_error"}}`

	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req

	svc := &OpenAIGatewayService{
		rateLimitService: &RateLimitService{accountRepo: repo},
		httpUpstream: &httpUpstreamRecorder{
			resp: &http.Response{
				StatusCode: http.StatusBadRequest,
				Header:     http.Header{"X-Request-Id": []string{"req_img_capability_lost"}},
				Body:       io.NopCloser(strings.NewReader(errorBody)),
			},
		},
	}
	parsed, err := svc.ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	account := &Account{
		ID:       205,
		Name:     "openai-oauth",
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Credentials: map[string]any{
			"access_token": "token-123",
		},
	}

	before := time.Now()
	result, err := svc.ForwardImages(context.Background(), c, account, body, parsed, "")

	require.Nil(t, result)
	require.Error(t, err)
	require.Len(t, repo.modelRateLimitCalls, 1)
	call := repo.modelRateLimitCalls[0]
	require.Equal(t, account.ID, call.accountID)
	require.Equal(t, openAIImageGenerationRateLimitKey, call.scope)
	require.WithinDuration(t, before.Add(openAIImageCapabilityLossCooldown), call.resetAt, time.Second)
}

func TestOpenAIGatewayServiceHandleUpstreamError_PassthroughCapabilityLossDoesNotCool(t *testing.T) {
	repo := &openAIImageRateLimitRepoStub{}
	svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}}
	account := &Account{ID: 206, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	body := []byte(`{"error":{"message":"Tool choice 'image_generation' not found in 'tools' parameter.","param":"tool_choice","type":"invalid_request_error"}}`)

	disabled := svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusBadRequest, http.Header{}, body, "gpt-5.5")

	require.False(t, disabled)
	require.Empty(t, repo.modelRateLimitCalls)
	_, wholeAccountBlocked := svc.openaiAccountRuntimeBlockUntil.Load(account.ID)
	require.False(t, wholeAccountBlocked)
}

func TestRateLimitServiceHandleOpenAIImageCapabilityLoss_IgnoresGenericBadRequest(t *testing.T) {
	repo := &openAIImageRateLimitRepoStub{}
	svc := &RateLimitService{accountRepo: repo}
	account := &Account{ID: 207, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	body := []byte(`{"error":{"message":"Invalid type for input[0].arguments"}}`)

	handled := svc.HandleOpenAIImageCapabilityLoss(context.Background(), account, http.StatusBadRequest, body)

	require.False(t, handled)
	require.Empty(t, repo.modelRateLimitCalls)
}

func TestRateLimitServiceHandleOpenAIImageCapabilityLoss_RespectsPlatformAndErrorCodePolicy(t *testing.T) {
	body := []byte(`{"error":{"message":"Tool choice 'image_generation' not found in 'tools' parameter.","param":"tool_choice","type":"invalid_request_error"}}`)

	t.Run("non_openai_platform", func(t *testing.T) {
		repo := &openAIImageRateLimitRepoStub{}
		svc := &RateLimitService{accountRepo: repo}
		account := &Account{ID: 208, Platform: PlatformAnthropic, Type: AccountTypeOAuth}

		handled := svc.HandleOpenAIImageCapabilityLoss(context.Background(), account, http.StatusBadRequest, body)

		require.False(t, handled)
		require.Empty(t, repo.modelRateLimitCalls)
	})

	t.Run("custom_error_code_policy_excludes_400", func(t *testing.T) {
		repo := &openAIImageRateLimitRepoStub{}
		svc := &RateLimitService{accountRepo: repo}
		account := &Account{
			ID:       209,
			Platform: PlatformOpenAI,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"custom_error_codes_enabled": true,
				"custom_error_codes":         []any{float64(http.StatusTooManyRequests)},
			},
		}

		require.False(t, account.ShouldHandleErrorCode(http.StatusBadRequest))
		handled := svc.HandleOpenAIImageCapabilityLoss(context.Background(), account, http.StatusBadRequest, body)

		require.False(t, handled)
		require.Empty(t, repo.modelRateLimitCalls)
	})
}

func TestIsOpenAIImageCapabilityLossError(t *testing.T) {
	capabilityLossBody := []byte(`{"error":{"message":"Tool choice 'image_generation' not found in 'tools' parameter.","param":"tool_choice","type":"invalid_request_error"}}`)
	genericBadRequestBody := []byte(`{"error":{"message":"Invalid type for input[0].arguments"}}`)

	require.True(t, isOpenAIImageCapabilityLossError(http.StatusBadRequest, capabilityLossBody))
	require.False(t, isOpenAIImageCapabilityLossError(http.StatusBadRequest, genericBadRequestBody))
	require.False(t, isOpenAIImageCapabilityLossError(http.StatusTooManyRequests, capabilityLossBody))
}

// issue #6171：上游"回文字没回图"是**这一轮**的结果（模型选择了说话），不是账号能力
// 失效。它同时被判为可重试（502）并驱动 failover，若还写 30 分钟账号级冷却，一次闲聊
// 回复就会沿号池把每个被重试到的账号依次冷却掉。冷却仍保留给结构化上游证据，见
// TestOpenAIGatewayServiceForwardImages_StructuredUnavailableCoolsImageCapability。
func TestOpenAIGatewayServiceForwardImages_TextFallbackDoesNotCoolImageCapability(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &openAIImageRateLimitRepoStub{}
	// gpt-image-1 uses the Responses bridge (not the Codex direct endpoint), so
	// the upstream body is the SSE stream this behavior acts on.
	body := []byte(`{"model":"gpt-image-1","prompt":"draw a cat"}`)
	upstreamSSE := "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r\",\"status\":\"completed\",\"model\":\"gpt-5.4-mini\",\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"Here's a polished image prompt for your request.\"}]}]}}\n\n"

	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req

	// 即便管理员把冷却配置成 7 分钟，文本推断也不得触发持久能力丢失；配置只改时长，
	// 不扩大触发来源。
	settingRepo := newMockSettingRepo()
	settingRepo.data[SettingKeyOpenAIImagesOAuthUnavailableCooldownSettings] = `{"cooldown_minutes":7}`
	svc := &OpenAIGatewayService{
		accountRepo:    repo,
		settingService: NewSettingService(settingRepo, &config.Config{}),
		httpUpstream: &httpUpstreamRecorder{
			resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(upstreamSSE)),
			},
		},
	}
	parsed, err := svc.ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	account := &Account{
		ID:       205,
		Name:     "openai-oauth",
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Credentials: map[string]any{
			"access_token": "token-123",
		},
	}

	result, err := svc.ForwardImages(context.Background(), c, account, body, parsed, "")

	require.Nil(t, result)
	require.Error(t, err)
	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.False(t, failoverErr.RetryableOnSameAccount)
	// 换号行为不变：该判据仍足以放弃本账号重试这一次请求……
	require.Equal(t, http.StatusBadGateway, failoverErr.StatusCode)
	// ……但不再写任何账号级状态，否则重试会把冷却一路刷到整个号池。
	require.Empty(t, repo.modelRateLimitCalls,
		"模型回文字只说明这一轮没出图，不构成账号 30 分钟不可用的证据")
}

// 对照不变式：上游 error 帧点名 image_generation_unavailable 时仍写冷却，
// 保证 #6171 的修复没有把这项能力保护整个废掉。
func TestOpenAIGatewayServiceForwardImages_StructuredUnavailableCoolsImageCapability(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &openAIImageRateLimitRepoStub{}
	body := []byte(`{"model":"gpt-image-1","prompt":"draw a cat"}`)
	upstreamSSE := "data: {\"type\":\"response.failed\",\"response\":{\"id\":\"r\",\"error\":" +
		"{\"type\":\"upstream_error\",\"code\":\"image_generation_unavailable\"," +
		"\"message\":\"image generation tool is not available for this account\"}}}\n\n"

	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req

	svc := &OpenAIGatewayService{
		accountRepo: repo,
		httpUpstream: &httpUpstreamRecorder{
			resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(upstreamSSE)),
			},
		},
	}
	parsed, err := svc.ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	account := &Account{
		ID:       206,
		Name:     "openai-oauth",
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Credentials: map[string]any{
			"access_token": "token-123",
		},
	}

	before := time.Now()
	result, err := svc.ForwardImages(context.Background(), c, account, body, parsed, "")

	require.Nil(t, result)
	require.Error(t, err)
	require.Len(t, repo.modelRateLimitCalls, 1)
	call := repo.modelRateLimitCalls[0]
	require.Equal(t, account.ID, call.accountID)
	require.Equal(t, openAIImageGenerationRateLimitKey, call.scope)
	require.WithinDuration(t, before.Add(openAIImagesOAuthUnavailableDefaultCooldown), call.resetAt, time.Second)
}

func TestOpenAIGatewayService_CoolOpenAIImagesOAuthToolUsesConfiguredCooldown(t *testing.T) {
	accountRepo := &openAIImageRateLimitRepoStub{}
	settingRepo := newMockSettingRepo()
	settingRepo.data[SettingKeyOpenAIImagesOAuthUnavailableCooldownSettings] = `{"cooldown_minutes":7}`
	svc := &OpenAIGatewayService{
		accountRepo:    accountRepo,
		settingService: NewSettingService(settingRepo, &config.Config{}),
	}

	before := time.Now()
	svc.coolOpenAIImagesOAuthTool(context.Background(), &Account{ID: 206, Platform: PlatformOpenAI, Type: AccountTypeOAuth})

	require.Len(t, accountRepo.modelRateLimitCalls, 1)
	require.Equal(t, openAIImageGenerationRateLimitKey, accountRepo.modelRateLimitCalls[0].scope)
	require.WithinDuration(t, before.Add(7*time.Minute), accountRepo.modelRateLimitCalls[0].resetAt, time.Second)
}

func TestRateLimitServiceHandleOpenAIImageCapabilityLossUsesConfiguredCooldown(t *testing.T) {
	repo := &openAIImageRateLimitRepoStub{}
	settingRepo := newMockSettingRepo()
	settingRepo.data[SettingKeyOpenAIImagesOAuthUnavailableCooldownSettings] = `{"cooldown_minutes":7}`
	svc := &RateLimitService{accountRepo: repo}
	svc.SetSettingService(NewSettingService(settingRepo, &config.Config{}))
	account := &Account{ID: 210, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	body := []byte(`{"error":{"message":"Tool choice 'image_generation' not found in 'tools' parameter.","param":"tool_choice","type":"invalid_request_error"}}`)

	before := time.Now()
	handled := svc.HandleOpenAIImageCapabilityLoss(context.Background(), account, http.StatusBadRequest, body)

	require.True(t, handled)
	require.Len(t, repo.modelRateLimitCalls, 1)
	require.Equal(t, openAIImageGenerationRateLimitKey, repo.modelRateLimitCalls[0].scope)
	require.WithinDuration(t, before.Add(7*time.Minute), repo.modelRateLimitCalls[0].resetAt, time.Second)
}

func TestImageCapability_HandleOpenAIImageRateLimit_ResetPriorityAndIsolation(t *testing.T) {
	require.Equal(t, "openai:image_generation", openAIImageGenerationRateLimitKey)

	t.Run("retry_after_wins_over_body", func(t *testing.T) {
		repo := &openAIImageRateLimitRepoStub{}
		svc := &RateLimitService{accountRepo: repo}
		account := &Account{ID: 221, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
		headers := http.Header{"Retry-After": {"12"}}
		body := []byte(`{"error":{"type":"rate_limit_exceeded","message":"Rate limit reached for gpt-image-2-codex on input-images per min. Please try again in 2s."}}`)
		before := time.Now()
		require.True(t, svc.HandleOpenAIImageRateLimit(context.Background(), account, http.StatusTooManyRequests, headers, body))
		require.Len(t, repo.modelRateLimitCalls, 1)
		require.Equal(t, openAIImageGenerationRateLimitKey, repo.modelRateLimitCalls[0].scope)
		require.WithinDuration(t, before.Add(12*time.Second), repo.modelRateLimitCalls[0].resetAt, time.Second)
		require.True(t, account.isModelRateLimitedWithContext(WithOpenAIImageGenerationIntent(context.Background()), "gpt-5.4"))
		require.True(t, account.isModelRateLimitedWithContext(context.Background(), "gpt-image-2"))
		require.False(t, account.isModelRateLimitedWithContext(context.Background(), "gpt-5.4"), "text requests without image intent stay schedulable")
	})

	t.Run("try_again_in_body_parsed", func(t *testing.T) {
		repo := &openAIImageRateLimitRepoStub{}
		svc := &RateLimitService{accountRepo: repo}
		account := &Account{ID: 222, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
		body := []byte(`{"error":{"type":"rate_limit_exceeded","message":"Rate limit reached for gpt-image-2-codex (for limit gpt-image) on input-images per min. Please try again in 2s."}}`)
		before := time.Now()
		require.True(t, svc.HandleOpenAIImageRateLimit(context.Background(), account, http.StatusTooManyRequests, http.Header{}, body))
		require.Len(t, repo.modelRateLimitCalls, 1)
		require.WithinDuration(t, before.Add(2*time.Second), repo.modelRateLimitCalls[0].resetAt, time.Second)
	})

	t.Run("defaults_to_one_minute_and_does_not_block_whole_account", func(t *testing.T) {
		repo := &openAIImageRateLimitRepoStub{}
		rl := &RateLimitService{accountRepo: repo}
		svc := &OpenAIGatewayService{rateLimitService: rl}
		account := &Account{ID: 223, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
		body := []byte(`{"error":{"type":"rate_limit_exceeded","message":"Rate limit reached for gpt-image-2-codex (for limit gpt-image) on input-images per min."}}`)
		before := time.Now()
		disabled := svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusTooManyRequests, http.Header{}, body, "gpt-image-2")
		require.False(t, disabled)
		require.False(t, svc.isOpenAIAccountRuntimeBlocked(account))
		require.Len(t, repo.modelRateLimitCalls, 1)
		require.WithinDuration(t, before.Add(time.Minute), repo.modelRateLimitCalls[0].resetAt, time.Second)
	})
}
