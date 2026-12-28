package handler

import (
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// ──────────────────────────────────────────────────────────
// Canonical inbound / upstream endpoint paths.
// All normalization and derivation reference this single set
// of constants — add new paths HERE when a new API surface
// is introduced.
// ──────────────────────────────────────────────────────────

const (
	EndpointMessages                   = "/v1/messages"
	EndpointSystemOne                  = "/v1/systemone"
	EndpointChatCompletions            = "/v1/chat/completions"
	EndpointResponses                  = "/v1/responses"
	EndpointResponsesCompact           = EndpointResponses + "/compact"
	EndpointResponsesInputTokens       = EndpointResponses + "/input_tokens"
	EndpointImagesGenerations          = "/v1/images/generations"
	EndpointImagesEdits                = "/v1/images/edits"
	EndpointImageTasks                 = "/v1/images/tasks"
	EndpointEmbeddings                 = "/v1/embeddings"
	EndpointXSearch                    = "/x_search"
	EndpointAlphaSearch                = "/v1/alpha/search"
	EndpointGeminiModels               = "/v1beta/models"
	EndpointGeminiCachedContents       = "/v1beta/cachedContents"
	EndpointAntigravityGenerateContent = "/v1internal:streamGenerateContent"
)

// gin.Context keys used by the middleware and helpers below.
const (
	ctxKeyInboundEndpoint        = "_gateway_inbound_endpoint"
	ctxKeyActualUpstreamEndpoint = "_gateway_actual_upstream_endpoint"
)

// ──────────────────────────────────────────────────────────
// Normalization functions
// ──────────────────────────────────────────────────────────

// NormalizeInboundEndpoint maps a raw request path (which may carry
// prefixes like /antigravity, /openai) to its canonical form.
//
//	"/antigravity/v1/messages"   → "/v1/messages"
//	"/v1/chat/completions"       → "/v1/chat/completions"
//	"/openai/v1/responses/foo"   → "/v1/responses"
//	"/v1beta/models/gemini:gen"  → "/v1beta/models"
func NormalizeInboundEndpoint(path string) string {
	path = strings.TrimSpace(path)
	if suffix, ok := responsesInboundSuffix(path); ok {
		if suffix == "/input_tokens" || strings.HasPrefix(suffix, "/input_tokens/") {
			return EndpointResponsesInputTokens
		}
		if suffix == "/compact" || strings.HasPrefix(suffix, "/compact/") {
			return EndpointResponsesCompact
		}
		return EndpointResponses
	}
	switch {
	case path == "/alpha/search" || path == EndpointAlphaSearch || path == "/backend-api/codex/alpha/search":
		return EndpointAlphaSearch
	case strings.Contains(path, EndpointChatCompletions):
		return EndpointChatCompletions
	case strings.Contains(path, EndpointMessages):
		return EndpointMessages
	case strings.Contains(path, EndpointSystemOne):
		return EndpointSystemOne
	case strings.Contains(path, EndpointImagesGenerations) || strings.Contains(path, "/images/generations"):
		return EndpointImagesGenerations
	case strings.Contains(path, EndpointImagesEdits) || strings.Contains(path, "/images/edits"):
		return EndpointImagesEdits
	case strings.Contains(path, EndpointImageTasks) || strings.Contains(path, "/images/tasks/"):
		return EndpointImageTasks
	case strings.Contains(path, EndpointEmbeddings):
		return EndpointEmbeddings
	case strings.Contains(path, EndpointXSearch):
		return EndpointXSearch
	case strings.Contains(path, EndpointGeminiModels):
		return EndpointGeminiModels
	case strings.Contains(path, EndpointGeminiCachedContents):
		return EndpointGeminiCachedContents
	default:
		return path
	}
}

// responsesInboundSuffix finds the first complete Responses endpoint. The
// unversioned roots are exact aliases, not arbitrary prefixes or substrings.
func responsesInboundSuffix(path string) (string, bool) {
	for _, root := range [...]string{"/responses", "/backend-api/codex/responses"} {
		if suffix, ok := strings.CutPrefix(path, root); ok && (suffix == "" || suffix[0] == '/') {
			return suffix, true
		}
	}
	for {
		_, suffix, found := strings.Cut(path, EndpointResponses)
		if !found {
			return "", false
		}
		if suffix == "" || suffix[0] == '/' {
			return suffix, true
		}
		path = suffix
	}
}

// DeriveUpstreamEndpoint determines the upstream endpoint from the
// account platform and the normalized inbound endpoint.
//
// Platform-specific rules:
//   - OpenAI always forwards to /v1/responses (with optional subpath
//     such as /v1/responses/compact preserved from the raw URL).
//   - Anthropic  → /v1/messages
//   - Gemini     → /v1beta/models
//   - Antigravity → /v1/messages (Claude) or gemini (Gemini)
//   - Antigravity routes may target either Claude or Gemini, so the
//     inbound endpoint is used to distinguish.
func DeriveUpstreamEndpoint(inbound, rawRequestPath, platform string) string {
	inbound = strings.TrimSpace(inbound)

	switch platform {
	case service.PlatformOpenAI:
		if inbound == EndpointImagesGenerations || inbound == EndpointImagesEdits || inbound == EndpointAlphaSearch || inbound == EndpointEmbeddings {
			return inbound
		}
		// Responses input-token preflight is a first-class upstream endpoint.
		if inbound == EndpointResponsesInputTokens {
			return EndpointResponsesInputTokens
		}
		// OpenAI forwards everything to the Responses API.
		// Preserve subresource suffix (e.g. /v1/responses/compact).
		if suffix := responsesSubpathSuffix(rawRequestPath); suffix != "" {
			return EndpointResponses + suffix
		}
		if inbound == EndpointResponsesCompact {
			return EndpointResponsesCompact
		}
		return EndpointResponses

	case service.PlatformAnthropic:
		return EndpointMessages

	case service.PlatformTypeSafe:
		return EndpointSystemOne

	case service.PlatformGemini:
		if inbound == EndpointGeminiCachedContents {
			return EndpointGeminiCachedContents
		}
		return EndpointGeminiModels

	case service.PlatformAntigravity:
		// Antigravity accounts serve both Claude and Gemini.
		if inbound == EndpointGeminiModels {
			return EndpointGeminiModels
		}
		return EndpointMessages
	}

	// Unknown platform — fall back to inbound.
	return inbound
}

// responsesSubpathSuffix extracts the part after "/responses" in a raw
// request path, e.g. "/openai/v1/responses/compact" → "/compact".
// Returns "" when there is no meaningful suffix.
func responsesSubpathSuffix(rawPath string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(rawPath), "/")
	idx := strings.LastIndex(trimmed, "/responses")
	if idx < 0 {
		return ""
	}
	suffix := trimmed[idx+len("/responses"):]
	if suffix == "" || suffix == "/" {
		return ""
	}
	if !strings.HasPrefix(suffix, "/") {
		return ""
	}
	return suffix
}

// ──────────────────────────────────────────────────────────
// Middleware
// ──────────────────────────────────────────────────────────

// InboundEndpointMiddleware normalizes the request path and stores the
// canonical inbound endpoint in gin.Context so that every handler in
// the chain can read it via GetInboundEndpoint.
//
// Apply this middleware to all gateway route groups.
func InboundEndpointMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		path := ""
		if c.Request != nil && c.Request.URL != nil {
			path = c.Request.URL.Path
		}
		if path == "" {
			path = c.FullPath()
		}
		c.Set(ctxKeyInboundEndpoint, NormalizeInboundEndpoint(path))
		c.Next()
	}
}

// ──────────────────────────────────────────────────────────
// Context helpers — used by handlers before building
// RecordUsageInput.
// ──────────────────────────────────────────────────────────

// GetInboundEndpoint returns the canonical inbound endpoint stored by
// InboundEndpointMiddleware. If the middleware did not run (e.g. in
// tests), it falls back to normalizing c.Request.URL.Path on the fly
// (preferring the raw request path over c.FullPath(), which collapses
// wildcard route patterns such as "/v1/responses/*subpath" and would
// otherwise mis-normalize concrete requests like "/v1/responses/compact"
// to the root Responses endpoint).
func GetInboundEndpoint(c *gin.Context) string {
	if v, ok := c.Get(ctxKeyInboundEndpoint); ok {
		if s, ok := v.(string); ok && s != "" {
			return s
		}
	}
	// Fallback: normalize on the fly.
	path := ""
	if c != nil {
		if c.Request != nil && c.Request.URL != nil {
			path = c.Request.URL.Path
		}
		if path == "" {
			path = c.FullPath()
		}
	}
	return NormalizeInboundEndpoint(path)
}

// GetUpstreamEndpoint derives the upstream endpoint from the context
// and the account platform. Handlers call this after scheduling an
// account, passing account.Platform.
func GetUpstreamEndpoint(c *gin.Context, platform string) string {
	// The OpenAI forwarding service keeps its own runtime endpoint in a separate
	// context key. Prefer it for the platforms that service handles: on error
	// paths there may be no ForwardResult, and reporting the inbound endpoint
	// (e.g. /v1/responses) as the upstream one would be wrong for a forced
	// Chat Completions retry.
	if platform == service.PlatformOpenAI || platform == service.PlatformGrok || domain.IsCNProviderPlatform(platform) {
		if endpoint := service.GetActualOpenAIUpstreamEndpoint(c); endpoint != "" {
			return endpoint
		}
	}
	if c != nil {
		if value, ok := c.Get(ctxKeyActualUpstreamEndpoint); ok {
			if endpoint, ok := value.(string); ok && endpoint != "" {
				return endpoint
			}
		}
	}
	inbound := GetInboundEndpoint(c)
	rawPath := ""
	if c != nil && c.Request != nil && c.Request.URL != nil {
		rawPath = c.Request.URL.Path
	}
	return DeriveUpstreamEndpoint(inbound, rawPath, platform)
}

func setActualUpstreamEndpoint(c *gin.Context, endpoint string) {
	if c != nil {
		c.Set(ctxKeyActualUpstreamEndpoint, strings.TrimSpace(endpoint))
	}
}

func shouldUseAntigravityCompat(account *service.Account) bool {
	return account != nil && account.Platform == service.PlatformAntigravity && account.Type == service.AccountTypeOAuth
}
