package middleware

import (
	"net/http"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/gin-gonic/gin"
)

const requestBodyLimitKey = "gateway_request_body_limit"

// GatewayRequestBodyLimit returns the configured per-route limit, or zero
// when this request did not traverse the limit middleware.
func GatewayRequestBodyLimit(c *gin.Context) int64 {
	return c.GetInt64(requestBodyLimitKey)
}

// RequestBodyLimit 使用 MaxBytesReader 限制请求体大小，并按需挂载实例级请求体内存预算。
func RequestBodyLimit(maxBytes int64, budgets ...*pkghttputil.BodyMemoryBudget) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request != nil && maxBytes > 0 && c.Request.ContentLength > maxBytes {
			c.AbortWithStatusJSON(http.StatusRequestEntityTooLarge, gin.H{
				"error": gin.H{
					"type":    "invalid_request_error",
					"message": pkghttputil.RequestBodyTooLargeClientMessage,
				},
			})
			return
		}
		if len(budgets) > 0 && budgets[0] != nil && c.Request != nil {
			ctx, release := pkghttputil.WithRequestBodyMemoryBudget(c.Request.Context(), budgets[0])
			defer release()
			c.Request = c.Request.WithContext(ctx)
		}
		if limit := GatewayRequestBodyLimit(c); limit == 0 || maxBytes < limit {
			c.Set(requestBodyLimitKey, maxBytes)
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBytes)
		c.Next()
	}
}
