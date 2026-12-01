package handler

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func writeGrokMissingUsageChatError(c *gin.Context, err *service.UpstreamFailoverError, streamStarted bool) bool {
	if err == nil || err.StatusCode != http.StatusBadGateway || err.Reason != service.GrokMissingUsageReason {
		return false
	}
	body := gin.H{"error": gin.H{
		"type": "upstream_error", "code": string(service.GrokMissingUsageReason), "message": service.GrokMissingUsageMessage,
	}}
	if streamStarted || c.Writer.Written() {
		if flusher, ok := c.Writer.(http.Flusher); ok {
			payload, _ := json.Marshal(body)
			// A raw upstream may have closed before the blank line that ends its last frame.
			if _, writeErr := fmt.Fprintf(c.Writer, "\nevent: error\ndata: %s\n\n", payload); writeErr != nil {
				_ = c.Error(writeErr)
			}
			flusher.Flush()
		}
		return true
	}
	c.JSON(http.StatusBadGateway, body)
	return true
}
