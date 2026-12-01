package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

const standaloneGrokSearchKey = "standalone_grok_search"

type xSearchRequest struct {
	Query      string `json:"query"`
	Model      string `json:"model"`
	Stream     bool   `json:"stream"`
	MaxResults int    `json:"max_results"`
}

// XSearch exposes an independent capability endpoint while reusing the
// Responses account selection, failover and response streaming path.
func (h *OpenAIGatewayHandler) XSearch(c *gin.Context) {
	// V06-T33 AC95：每次独立搜索调用在入口绑定一个服务端结算事件 ID。
	// 换号重试复用同一个 ID；结算时它优先于 client ID，避免同名 client ID 合并独立扣款。
	c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(),
		ctxkey.ForcedBillingRequestID, "web_search:"+uuid.NewString()))

	apiKey, ok := middleware.GetAPIKeyFromContext(c)
	if !ok || apiKey == nil || apiKey.Group == nil || apiKey.Group.Platform != service.PlatformGrok {
		h.errorResponse(c, http.StatusNotFound, "not_found_error", "Search is not available for this API key")
		return
	}
	var req xSearchRequest
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.Query) == "" {
		h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", "query is required")
		return
	}
	structured := c.Request.URL.Path != EndpointXSearch
	model := strings.TrimSpace(req.Model)
	if model == "" {
		model = "grok-4-1-fast"
		if structured {
			model = "grok" // Use the configured Grok default through normal routing.
		}
	}
	input := req.Query
	tool := "x_search"
	if c.Request.URL.Path == "/v1/web_search" {
		tool = "web_search"
	}
	bodyFields := map[string]any{}
	if structured {
		req.Stream = false
		input = service.PrepareGrokStructuredSearch(c, strings.TrimSpace(req.Query), req.MaxResults)
		bodyFields["include"] = []string{tool + "_call.action.sources"}
		bodyFields["store"] = false
	}
	bodyFields["model"] = model
	bodyFields["input"] = input
	bodyFields["stream"] = req.Stream
	bodyFields["tools"] = []map[string]string{{"type": tool}}
	body, err := json.Marshal(bodyFields)
	if err != nil {
		h.errorResponse(c, http.StatusInternalServerError, "api_error", "failed to build x_search request")
		return
	}
	c.Set(standaloneGrokSearchKey, true)
	c.Set(ctxKeyInboundEndpoint, c.Request.URL.Path)
	setActualUpstreamEndpoint(c, EndpointResponses)
	c.Request.Body = io.NopCloser(bytes.NewReader(body))
	c.Request.ContentLength = int64(len(body))
	c.Request.URL.Path = EndpointResponses
	c.Request.URL.RawPath = ""
	h.Responses(c)
}

func isStandaloneGrokSearch(c *gin.Context) bool { return c.GetBool(standaloneGrokSearchKey) }
