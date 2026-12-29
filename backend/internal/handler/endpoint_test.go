package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func init() { gin.SetMode(gin.TestMode) }

// ──────────────────────────────────────────────────────────
// NormalizeInboundEndpoint
// ──────────────────────────────────────────────────────────

func TestNormalizeInboundEndpoint(t *testing.T) {
	tests := []struct {
		path string
		want string
	}{
		// Direct canonical paths.
		{"/v1/messages", EndpointMessages},
		{"/v1/systemone", EndpointSystemOne},
		{"/v1/chat/completions", EndpointChatCompletions},
		{"/v1/responses", EndpointResponses},
		{"/v1/responses/input_tokens", EndpointResponsesInputTokens},
		{"/v1/images/generations", EndpointImagesGenerations},
		{"/v1/images/edits", EndpointImagesEdits},
		{"/v1beta/models", EndpointGeminiModels},
		{"/v1beta/cachedContents", EndpointGeminiCachedContents},
		{"/v1beta/cachedContents/gfo2i2haszm3wbwiyivyok5cyddubfwsr77efg7h", EndpointGeminiCachedContents},

		// Prefixed paths (antigravity, openai).
		{"/antigravity/v1/messages", EndpointMessages},
		{"/openai/v1/responses", EndpointResponses},
		{"/openai/v1/responses/compact", EndpointResponsesCompact},
		{"/openai/v1/images/generations", EndpointImagesGenerations},
		{"/openai/v1/images/edits", EndpointImagesEdits},
		{"/antigravity/v1beta/models/gemini:generateContent", EndpointGeminiModels},

		// Gin route patterns with wildcards.
		{"/v1beta/models/*modelAction", EndpointGeminiModels},
		{"/v1/responses/*subpath", EndpointResponses},

		// Responses family: bare root, input_tokens / compact tails, and no
		// false match on a longer segment that merely starts with "responses".
		{"/v1/responses/compact", EndpointResponsesCompact},
		{"/v1/responses/input_tokens", EndpointResponsesInputTokens},
		{"/responses/input_tokens", EndpointResponsesInputTokens},
		{"/backend-api/codex/responses/input_tokens", EndpointResponsesInputTokens},
		{"/openai/v1/responses/input_tokens", EndpointResponsesInputTokens},
		{"/v1/responses-fake", "/v1/responses-fake"},
		{"/responses-fake", "/responses-fake"},
		{"/backend-api/codex/responses-fake/compact", "/backend-api/codex/responses-fake/compact"},
		{"/openai/v1/responses-fake/compact", "/openai/v1/responses-fake/compact"},
		{"/unrelated/responses/compact", "/unrelated/responses/compact"},

		// Unknown path is returned as-is.
		{"/v1/embeddings", "/v1/embeddings"},
		{"", ""},
		{"  /v1/messages  ", EndpointMessages},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			require.Equal(t, tt.want, NormalizeInboundEndpoint(tt.path))
		})
	}
}

// ──────────────────────────────────────────────────────────
// DeriveUpstreamEndpoint
// ──────────────────────────────────────────────────────────

func TestDeriveUpstreamEndpoint(t *testing.T) {
	tests := []struct {
		name     string
		inbound  string
		rawPath  string
		platform string
		want     string
	}{
		// Anthropic.
		{"anthropic messages", EndpointMessages, "/v1/messages", service.PlatformAnthropic, EndpointMessages},
		{"typesafe system one", EndpointSystemOne, "/v1/systemone", service.PlatformTypeSafe, EndpointSystemOne},

		// Gemini.
		{"gemini models", EndpointGeminiModels, "/v1beta/models/gemini:gen", service.PlatformGemini, EndpointGeminiModels},
		{"gemini cached contents", EndpointGeminiCachedContents, "/v1beta/cachedContents/abc", service.PlatformGemini, EndpointGeminiCachedContents},

		// OpenAI — always /v1/responses.
		{"openai responses root", EndpointResponses, "/v1/responses", service.PlatformOpenAI, EndpointResponses},
		{"openai responses input tokens", EndpointResponsesInputTokens, "/v1/responses/input_tokens", service.PlatformOpenAI, EndpointResponsesInputTokens},
		{"openai responses compact", EndpointResponsesCompact, "/openai/v1/responses/compact", service.PlatformOpenAI, EndpointResponsesCompact},
		{"openai responses nested", EndpointResponsesCompact, "/openai/v1/responses/compact/detail", service.PlatformOpenAI, EndpointResponsesCompact + "/detail"},
		{"openai compact without raw path", EndpointResponsesCompact, "", service.PlatformOpenAI, EndpointResponsesCompact},
		{"openai from messages", EndpointMessages, "/v1/messages", service.PlatformOpenAI, EndpointResponses},
		{"openai from completions", EndpointChatCompletions, "/v1/chat/completions", service.PlatformOpenAI, EndpointResponses},
		{"openai image generations", EndpointImagesGenerations, "/v1/images/generations", service.PlatformOpenAI, EndpointImagesGenerations},
		{"openai image edits", EndpointImagesEdits, "/openai/v1/images/edits", service.PlatformOpenAI, EndpointImagesEdits},
		{"openai embeddings from raw path", EndpointEmbeddings, "/v1/embeddings", service.PlatformOpenAI, EndpointEmbeddings},

		// Antigravity — uses inbound to pick Claude vs Gemini upstream.
		{"antigravity claude", EndpointMessages, "/antigravity/v1/messages", service.PlatformAntigravity, EndpointMessages},
		{"antigravity gemini", EndpointGeminiModels, "/antigravity/v1beta/models", service.PlatformAntigravity, EndpointGeminiModels},

		// Unknown platform — passthrough.
		{"unknown platform", "/v1/embeddings", "/v1/embeddings", "unknown", "/v1/embeddings"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, DeriveUpstreamEndpoint(tt.inbound, tt.rawPath, tt.platform))
		})
	}
}

// ──────────────────────────────────────────────────────────
// responsesSubpathSuffix
// ──────────────────────────────────────────────────────────

func TestResponsesSubpathSuffix(t *testing.T) {
	tests := []struct {
		raw  string
		want string
	}{
		{"/v1/responses", ""},
		{"/v1/responses/", ""},
		{"/v1/responses/compact", "/compact"},
		{"/openai/v1/responses/compact/detail", "/compact/detail"},
		{"/v1/messages", ""},
		{"", ""},
	}
	for _, tt := range tests {
		t.Run(tt.raw, func(t *testing.T) {
			require.Equal(t, tt.want, responsesSubpathSuffix(tt.raw))
		})
	}
}

// ──────────────────────────────────────────────────────────
// InboundEndpointMiddleware + context helpers
// ──────────────────────────────────────────────────────────

func TestInboundEndpointMiddleware(t *testing.T) {
	router := gin.New()
	router.Use(InboundEndpointMiddleware())

	var captured string
	router.POST("/v1/messages", func(c *gin.Context) {
		captured = GetInboundEndpoint(c)
		c.Status(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, EndpointMessages, captured)
}

func TestAC150InboundEndpointUsesConcreteWildcardPath(t *testing.T) {
	for _, withMiddleware := range []bool{true, false} {
		mode := "getter fallback"
		if withMiddleware {
			mode = "with middleware"
		}
		t.Run(mode, func(t *testing.T) {
			router := gin.New()
			if withMiddleware {
				router.Use(InboundEndpointMiddleware())
			}
			capture := func(c *gin.Context) {
				c.String(http.StatusOK, "%s", GetInboundEndpoint(c))
			}
			for _, root := range []string{"/v1/responses", "/responses", "/backend-api/codex/responses"} {
				router.POST(root, capture)
				router.POST(root+"/*subpath", capture)
			}
			router.POST("/v1beta/models/*modelAction", capture)
			for _, root := range []string{"/v1/responses", "/responses", "/backend-api/codex/responses"} {
				for _, tc := range []struct{ suffix, want string }{
					{"", EndpointResponses},
					{"/compact", "/v1/responses/compact"},
					{"/compact/detail", "/v1/responses/compact"},
					{"/resp_fixture/cancel", EndpointResponses},
					{"/compact-fake", EndpointResponses},
				} {
					path := root + tc.suffix
					t.Run(path, func(t *testing.T) {
						rec := httptest.NewRecorder()
						router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
						require.Equal(t, http.StatusOK, rec.Code)
						require.Equal(t, tc.want, rec.Body.String())
					})
				}
			}
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-fixture:generateContent", nil))
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, EndpointGeminiModels, rec.Body.String())
		})
	}
}

func TestGetInboundEndpoint_FallbackWithoutMiddleware(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/antigravity/v1/messages", nil)

	// Middleware did not run — fallback to normalizing c.Request.URL.Path.
	got := GetInboundEndpoint(c)
	require.Equal(t, EndpointMessages, got)
}

func TestGetUpstreamEndpoint_PrefersActualAntigravityCompatEndpoint(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, EndpointChatCompletions, nil)
	c.Set(ctxKeyInboundEndpoint, EndpointChatCompletions)
	setActualUpstreamEndpoint(c, EndpointAntigravityGenerateContent)

	require.Equal(t, EndpointAntigravityGenerateContent, GetUpstreamEndpoint(c, service.PlatformAntigravity))
}

// TestGetUpstreamEndpoint_PrefersOpenAIRuntimeEndpoint covers AC207: an inbound
// /v1/responses request that was actually forwarded as raw Chat Completions must
// be attributed to /v1/chat/completions, not to the inbound path. This is the
// path where no ForwardResult exists (a 503 or transport failure), so the
// runtime value is the only source of truth.
func TestGetUpstreamEndpoint_PrefersOpenAIRuntimeEndpoint(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, EndpointResponses, nil)
	c.Set(ctxKeyInboundEndpoint, EndpointResponses)
	service.SetActualOpenAIUpstreamEndpoint(c, EndpointChatCompletions)

	require.Equal(t, EndpointChatCompletions, GetUpstreamEndpoint(c, service.PlatformOpenAI))
}

// TestGetUpstreamEndpoint_IgnoresOpenAIRuntimeEndpointForOtherPlatforms keeps the
// new branch narrow: Anthropic accounts must still derive from the inbound path
// even if the OpenAI runtime key happens to be set.
func TestGetUpstreamEndpoint_IgnoresOpenAIRuntimeEndpointForOtherPlatforms(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, EndpointMessages, nil)
	c.Set(ctxKeyInboundEndpoint, EndpointMessages)
	service.SetActualOpenAIUpstreamEndpoint(c, EndpointChatCompletions)

	require.Equal(t, EndpointMessages, GetUpstreamEndpoint(c, service.PlatformAnthropic))
}

func TestGetUpstreamEndpoint_FullFlow(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses/compact", nil)

	// Simulate middleware.
	c.Set(ctxKeyInboundEndpoint, NormalizeInboundEndpoint(c.Request.URL.Path))

	got := GetUpstreamEndpoint(c, service.PlatformOpenAI)
	require.Equal(t, "/v1/responses/compact", got)
}
