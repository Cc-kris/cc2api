package middleware

import (
	"context"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// ClientRequestID ensures every request has a unique client_request_id in request.Context().
//
// This is used by the Ops monitoring module for end-to-end request correlation.
func ClientRequestID() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request == nil {
			c.Next()
			return
		}

		if v, ok := c.Request.Context().Value(ctxkey.ClientRequestID).(string); ok && strings.TrimSpace(v) != "" {
			normalized, valid := normalizeCorrelationID(v)
			if !valid {
				normalized = uuid.New().String()
			}
			if normalized != v {
				ctx := context.WithValue(c.Request.Context(), ctxkey.ClientRequestID, normalized)
				requestLogger := logger.FromContext(ctx).With(zap.String("client_request_id", normalized))
				ctx = logger.IntoContext(ctx, requestLogger)
				c.Request = c.Request.WithContext(ctx)
			}
			c.Next()
			return
		}

		id := uuid.New().String()
		ctx := context.WithValue(c.Request.Context(), ctxkey.ClientRequestID, id)
		requestLogger := logger.FromContext(ctx).With(zap.String("client_request_id", strings.TrimSpace(id)))
		ctx = logger.IntoContext(ctx, requestLogger)
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}
}
