package handler

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// TestChatCompletionsRejectsGPTImageModelsBeforeScheduling covers V07-AC82 for
// raw image-model requests: both Chat Completions entry points must answer with
// the existing 400 envelope before account selection or concurrency acquisition.
func TestChatCompletionsRejectsGPTImageModelsBeforeScheduling(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, model := range []string{"gpt-image-1", "gpt-image-1.5", "gpt-image-2", " GPT-IMAGE-2 "} {
		for _, handlerName := range []string{"gateway", "openai_gateway"} {
			t.Run(handlerName+"/"+model, func(t *testing.T) {
				acquireCalls := newImageChatConcurrencyCounter()
				handlers := newImageChatRejectionHandlers(t, nil, acquireCalls.cache())

				recorder := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(recorder)
				body := []byte(fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"draw"}]}`, model))
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
				setImageChatTestAuth(c)

				handlers.call(t, handlerName)(c)

				assertImageChatRejection(t, recorder, c)
				require.Zero(t, acquireCalls.Load(), "rejection must happen before user/account concurrency")
			})
		}
	}
}

// TestChatCompletionsRejectsChannelMappedGPTImageModelsBeforeScheduling covers
// the mapped-model half of V07-AC82: a channel may map a plain text model onto
// a GPT image model, and that resolved model must be rejected as well before
// any scheduling happens.
func TestChatCompletionsRejectsChannelMappedGPTImageModelsBeforeScheduling(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const groupID = int64(9242)
	channelService := newImageChatChannelService(groupID, "gpt-5.5", "gpt-image-2")

	for _, handlerName := range []string{"gateway", "openai_gateway"} {
		t.Run(handlerName, func(t *testing.T) {
			acquireCalls := newImageChatConcurrencyCounter()
			handlers := newImageChatRejectionHandlers(t, channelService, acquireCalls.cache())

			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			body := []byte(`{"model":"gpt-5.5","messages":[{"role":"user","content":"draw"}]}`)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
			setImageChatTestAuthWithGroup(c, groupID)

			handlers.call(t, handlerName)(c)

			assertImageChatRejection(t, recorder, c)
			require.Zero(t, acquireCalls.Load(), "mapped-image rejection must happen before user/account concurrency")
		})
	}
}

// TestIsGPTImageGenerationModelExcludesGrokImageFamily guards the boundary
// between the GPT-only whitelist used by the Chat rejection and the wider
// Images routing predicate: Grok image models stay on their normal chat path.
func TestIsGPTImageGenerationModelExcludesGrokImageFamily(t *testing.T) {
	for _, model := range []string{"gpt-image-1", "GPT-Image-2", " gpt-image-1.5 ", "gpt-image-3"} {
		require.True(t, service.IsGPTImageGenerationModel(model), model)
	}
	for _, model := range []string{
		"", "gpt-image", "gpt-5.5", "gpt-4o",
		"grok-imagine", "grok-imagine-edit", "grok-imagine-image", "grok-imagine-image-2",
	} {
		require.False(t, service.IsGPTImageGenerationModel(model), model)
	}
}

type imageChatHandlers struct {
	gateway       *GatewayHandler
	openaiGateway *OpenAIGatewayHandler
}

func (h imageChatHandlers) call(t *testing.T, name string) func(*gin.Context) {
	t.Helper()
	switch name {
	case "gateway":
		return h.gateway.ChatCompletions
	case "openai_gateway":
		return h.openaiGateway.ChatCompletions
	default:
		t.Fatalf("unknown handler %q", name)
		return nil
	}
}

func newImageChatRejectionHandlers(t *testing.T, channelService *service.ChannelService, cache *concurrencyCacheMock) imageChatHandlers {
	t.Helper()
	return imageChatHandlers{
		gateway: &GatewayHandler{
			gatewayService:    newImageChatGatewayService(channelService),
			concurrencyHelper: NewConcurrencyHelper(service.NewConcurrencyService(cache), SSEPingFormatNone, time.Second),
		},
		openaiGateway: &OpenAIGatewayHandler{
			gatewayService:      newImageChatOpenAIGatewayService(channelService),
			billingCacheService: &service.BillingCacheService{},
			apiKeyService:       &service.APIKeyService{},
			concurrencyHelper:   NewConcurrencyHelper(service.NewConcurrencyService(cache), SSEPingFormatNone, time.Second),
		},
	}
}

func newImageChatGatewayService(channelService *service.ChannelService) *service.GatewayService {
	return service.NewGatewayService(
		nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
		nil, nil, nil, nil, nil, nil, nil, nil, nil,
		channelService, nil, nil, nil,
	)
}

func newImageChatOpenAIGatewayService(channelService *service.ChannelService) *service.OpenAIGatewayService {
	return service.NewOpenAIGatewayService(
		nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
		channelService, nil, nil, nil, nil,
	)
}

func newImageChatChannelService(groupID int64, requestedModel, mappedModel string) *service.ChannelService {
	return service.NewChannelService(&openAIWSUsageHandlerChannelRepoStub{
		channels: []service.Channel{{
			ID:       groupID + 1,
			Name:     "image-mapped-channel",
			Status:   service.StatusActive,
			GroupIDs: []int64{groupID},
			ModelMapping: map[string]map[string]string{
				service.PlatformOpenAI: {requestedModel: mappedModel},
			},
		}},
		groupPlatforms: map[int64]string{groupID: service.PlatformOpenAI},
	}, nil, nil, nil)
}

func newImageChatConcurrencyCounter() *imageChatConcurrencyCounter {
	return &imageChatConcurrencyCounter{}
}

type imageChatConcurrencyCounter struct {
	calls atomic.Int64
}

func (c *imageChatConcurrencyCounter) Load() int64 { return c.calls.Load() }

func (c *imageChatConcurrencyCounter) cache() *concurrencyCacheMock {
	return &concurrencyCacheMock{
		acquireUserSlotFn: func(context.Context, int64, int, string) (bool, error) {
			c.calls.Add(1)
			return true, nil
		},
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) {
			c.calls.Add(1)
			return true, nil
		},
	}
}

func assertImageChatRejection(t *testing.T, recorder *httptest.ResponseRecorder, c *gin.Context) {
	t.Helper()
	require.Equal(t, http.StatusBadRequest, recorder.Code)
	require.Equal(t, "invalid_request_error", gjson.Get(recorder.Body.String(), "error.type").String())
	require.Contains(t, gjson.Get(recorder.Body.String(), "error.message").String(), "Chat Completions")
	require.NotContains(t, recorder.Body.String(), "usage", "rejection must not produce a usage payload")
	_, selected := c.Get(opsAccountIDKey)
	require.False(t, selected, "rejection must happen before account selection")
}

func setImageChatTestAuth(c *gin.Context) {
	apiKey := &service.APIKey{ID: 4348, UserID: 4348, User: &service.User{ID: 4348}}
	c.Set(string(middleware.ContextKeyAPIKey), apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.UserID, Concurrency: 1})
}

func setImageChatTestAuthWithGroup(c *gin.Context, groupID int64) {
	apiKey := &service.APIKey{ID: 4348, UserID: 4348, GroupID: &groupID, User: &service.User{ID: 4348}}
	c.Set(string(middleware.ContextKeyAPIKey), apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: apiKey.UserID, Concurrency: 1})
}
