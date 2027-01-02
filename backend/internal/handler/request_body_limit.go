package handler

import (
	"context"
	"errors"
	"net/http"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// handleRequestBodyReadError handles client cancellation and temporary capacity
// overload before callers classify malformed or oversized request bodies.
//
// Deterministic failures (503 memory budget, 413 max bytes, 408 read timeout,
// Content-Encoding decode errors) are never masked as a client that went away
// (499).
func handleRequestBodyReadError(c *gin.Context, reqLog *zap.Logger, err error) bool {
	if err != nil && !pkghttputil.IsDeterministicRequestBodyReadError(err) && failoverClientGone(c) {
		logRequestBodyReadFailure(reqLog, pkghttputil.DescribeRequestBodyReadFailure(c.Request, err))
		if c != nil && c.Writer != nil && !c.Writer.Written() {
			c.Status(statusClientClosedRequest)
		}
		c.Abort()
		return true
	}
	return middleware2.RejectRequestBodyMemoryOverload(c, err)
}

// handleGoogleRequestBodyReadError mirrors handleRequestBodyReadError for
// Gemini v1beta endpoints, preserving Google's 499 CANCELLED JSON envelope when
// the request context was already canceled before any body bytes were read
// (consistent with googleConcurrencyError) while keeping empty-body 499 for
// mid-upload client disconnects and 503 for memory-budget overload.
func handleGoogleRequestBodyReadError(c *gin.Context, reqLog *zap.Logger, err error) bool {
	if err != nil && !pkghttputil.IsDeterministicRequestBodyReadError(err) && failoverClientGone(c) && errors.Is(err, context.Canceled) {
		if info, ok := pkghttputil.RequestBodyReadErrorInfo(err); ok && info != nil && info.BytesRead == 0 {
			logRequestBodyReadFailure(reqLog, pkghttputil.DescribeRequestBodyReadFailure(c.Request, err))
			if c != nil && c.Writer != nil && !c.Writer.Written() {
				googleConcurrencyError(c, context.Canceled, "user")
			}
			c.Abort()
			return true
		}
	}
	return handleRequestBodyReadError(c, reqLog, err)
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
