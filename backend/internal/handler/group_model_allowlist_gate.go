package handler

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// groupModelAllowlistRejected writes the 404 model_not_found response when the
// key's group allowlist does not admit model. It returns true when the request must stop.
func groupModelAllowlistRejected(c *gin.Context, apiKey *service.APIKey, model string) bool {
	if apiKey == nil || apiKey.Group == nil {
		return false
	}
	if service.GroupModelAllowlistAllows(apiKey.Group.ModelAllowlist, model) {
		return false
	}
	c.JSON(http.StatusNotFound, gin.H{"error": gin.H{"type": "invalid_request_error", "code": "model_not_found", "param": "model", "message": "model is not available"}})
	return true
}
