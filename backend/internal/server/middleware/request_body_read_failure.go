package middleware

import (
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// RejectRequestBodyReadError handles early ingress termination before the route
// handler runs. Cancelled clients have no response body and an uncommitted
// response is marked 499, matching the gateway handler's cancellation path.
// Deterministic failures (413 max bytes, 408 read timeout, Content-Encoding
// decode errors) always take precedence over a canceled request context so
// HTTP/1 deadline cancellation or body-close drain cannot mask them as 499.
func RejectRequestBodyReadError(c *gin.Context, component string, err error) bool {
	if err != nil && c != nil && c.Request != nil && c.Request.Context().Err() != nil && !httputil.IsDeterministicRequestBodyReadError(err) {
		LogRequestBodyReadFailure(c, component, httputil.DescribeRequestBodyReadFailure(c.Request, err))
		if c.Writer != nil && !c.Writer.Written() {
			c.Status(httputil.StatusClientClosedRequest)
		}
		c.Abort()
		return true
	}
	return RejectRequestBodyMemoryOverload(c, err)
}

// AbortWithRequestBodyReadFailure writes the shared response for a failed body
// read in middleware that inspects the body before the handler. It applies the
// same classification and payload-free diagnostics as the gateway handlers.
func AbortWithRequestBodyReadFailure(c *gin.Context, component string, err error) {
	failure := httputil.DescribeRequestBodyReadFailure(c.Request, err)
	if failure.Kind != httputil.RequestBodyReadErrorMaxBytes {
		LogRequestBodyReadFailure(c, component, failure)
	}
	c.AbortWithStatusJSON(failure.Status, gin.H{"error": gin.H{"type": "invalid_request_error", "message": failure.Message}})
}

// LogRequestBodyReadFailure emits the payload-free structured warning for a
// classified request body read failure with its component label.
func LogRequestBodyReadFailure(c *gin.Context, component string, failure httputil.RequestBodyReadFailure) {
	fields := append([]zap.Field{zap.String("component", component)}, failure.LogFields()...)
	logger.FromContext(c.Request.Context()).Warn("read request body failed", fields...)
}
