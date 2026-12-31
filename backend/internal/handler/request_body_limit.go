package handler

import (
	"errors"
	"net/http"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// handleRequestBodyReadError handles client cancellation before callers
// classify malformed or oversized request bodies.
//
// Deterministic failures (413 max bytes, 408 read timeout, Content-Encoding
// decode errors) are left to requestBodyReadFailure instead of being reported
// as a client that went away (499).
func handleRequestBodyReadError(c *gin.Context, reqLog *zap.Logger, err error) bool {
	if err != nil && !pkghttputil.IsDeterministicRequestBodyReadError(err) && failoverClientGone(c) {
		logRequestBodyReadFailure(reqLog, pkghttputil.DescribeRequestBodyReadFailure(c.Request, err))
		if c != nil && c.Writer != nil && !c.Writer.Written() {
			c.Status(statusClientClosedRequest)
		}
		c.Abort()
		return true
	}
	return false
}

func extractMaxBytesError(err error) (*http.MaxBytesError, bool) {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		return maxErr, true
	}
	return nil, false
}

func buildBodyTooLargeMessage(limit int64) string {
	return pkghttputil.RequestBodyTooLargeClientMessage
}
