package handler

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRequestBodyLimitTooLarge(t *testing.T) {
	gin.SetMode(gin.TestMode)

	limit := int64(16)
	payload := bytes.Repeat([]byte("a"), int(limit+1))

	t.Run("known_content_length_rejected_by_middleware", func(t *testing.T) {
		router := gin.New()
		router.Use(middleware.RequestBodyLimit(limit))
		router.POST("/test", func(c *gin.Context) {
			t.Fatal("middleware should reject known oversized Content-Length before handler")
		})
		req := httptest.NewRequest(http.MethodPost, "/test", bytes.NewReader(payload))
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, req)

		require.Equal(t, http.StatusRequestEntityTooLarge, recorder.Code)
		require.Contains(t, recorder.Body.String(), buildBodyTooLargeMessage(limit))
	})

	t.Run("unknown_content_length_triggers_handler_max_bytes_reader", func(t *testing.T) {
		handlerCalled := false
		router := gin.New()
		router.Use(middleware.RequestBodyLimit(limit))
		router.POST("/test", func(c *gin.Context) {
			handlerCalled = true
			_, err := io.ReadAll(c.Request.Body)
			if err != nil {
				status, message := requestBodyReadFailure(nil, c.Request, err)
				c.JSON(status, gin.H{"error": message})
				return
			}
			c.JSON(http.StatusOK, gin.H{"ok": true})
		})

		req := httptest.NewRequest(http.MethodPost, "/test", nil)
		req.Body = io.NopCloser(bytes.NewReader(payload))
		req.ContentLength = -1
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, req)

		require.True(t, handlerCalled, "streaming unknown-length request must reach handler MaxBytesReader branch")
		require.Equal(t, http.StatusRequestEntityTooLarge, recorder.Code)
		require.Contains(t, recorder.Body.String(), buildBodyTooLargeMessage(limit))
	})
}

func TestHandleRequestBodyReadErrorCancellation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name      string
		cancelled bool
		committed bool
		readErr   error
		handled   bool
	}{
		{name: "cancelled", cancelled: true, handled: true},
		{name: "cancelled_after_commit", cancelled: true, committed: true, handled: true},
		{name: "ordinary_read_error"},
		// Deterministic failures (408 timeout, 413 max bytes, Content-Encoding
		// decode errors) must reach requestBodyReadFailure even when ctx is canceled.
		{name: "read_timeout_with_cancelled_context", cancelled: true, readErr: &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}},
		{name: "max_bytes_with_cancelled_context", cancelled: true, readErr: &http.MaxBytesError{Limit: 1024}},
		{name: "decode_error_with_cancelled_context", cancelled: true, readErr: errors.New(`decode Content-Encoding "gzip": unexpected EOF`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancelled {
				cancel()
			}
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(ctx)
			if tc.committed {
				_, err := c.Writer.WriteString("already committed")
				require.NoError(t, err)
			}
			bodyBefore := recorder.Body.String()
			readErr := tc.readErr
			if readErr == nil {
				readErr = io.ErrUnexpectedEOF
			}
			require.Equal(t, tc.handled, handleRequestBodyReadError(c, nil, readErr))
			require.Equal(t, tc.handled, c.IsAborted())
			status := http.StatusOK
			if tc.handled && !tc.committed {
				status = statusClientClosedRequest
			}
			require.Equal(t, status, c.Writer.Status())
			require.Equal(t, bodyBefore, recorder.Body.String(), "cancelled clients must not receive an error body")
		})
	}
}

func TestHandleRequestBodyReadErrorMemoryBudgetOverload(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name      string
		path      string
		cancelled bool
	}{
		{name: "openai", path: "/v1/responses"},
		{name: "anthropic", path: "/v1/messages"},
		{name: "google", path: "/v1beta/models/gemini-2.5-pro:generateContent"},
		{name: "overload_wins_over_cancelled_ctx", path: "/v1/messages", cancelled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancelled {
				cancel()
			}
			c.Request = httptest.NewRequest(http.MethodPost, tc.path, nil).WithContext(ctx)

			require.True(t, handleRequestBodyReadError(c, nil, pkghttputil.ErrRequestBodyMemoryBudget))
			require.True(t, c.IsAborted())
			require.Equal(t, http.StatusServiceUnavailable, rec.Code)
			require.Equal(t, "1", rec.Header().Get("Retry-After"))
			require.Contains(t, rec.Body.String(), "Request body buffering capacity is exhausted")
			require.NotContains(t, rec.Body.String(), pkghttputil.RequestBodyTooLargeClientMessage)
		})
	}
}
