//go:build unit

package middleware

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestRejectRequestBodyReadErrorCancellation(t *testing.T) {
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
		// decode errors) must bypass client-gone 499 even when context is canceled.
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
			require.Equal(t, tc.handled, RejectRequestBodyReadError(c, "middleware.composite_route", readErr))
			require.Equal(t, tc.handled, c.IsAborted())
			status := http.StatusOK
			if tc.handled && !tc.committed {
				status = pkghttputil.StatusClientClosedRequest
			}
			require.Equal(t, status, c.Writer.Status())
			require.Equal(t, bodyBefore, recorder.Body.String())
		})
	}
}

func TestAbortWithRequestBodyReadFailureLogsAndPreservesLocal413(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("timeout logs payload-free fields and returns 408", func(t *testing.T) {
		core, logs := observer.New(zap.WarnLevel)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		req.ContentLength = 2048
		req.Header.Set("Content-Encoding", "gzip")
		c.Request = req.WithContext(logger.IntoContext(req.Context(), zap.New(core)))

		readErr := &pkghttputil.RequestBodyReadError{
			Err:       &net.OpError{Op: "read", Net: "tcp", Source: &net.TCPAddr{IP: net.IPv4(10, 0, 0, 9), Port: 443}, Err: os.ErrDeadlineExceeded},
			BytesRead: 512,
			Elapsed:   250 * time.Millisecond,
		}
		AbortWithRequestBodyReadFailure(c, "middleware.composite_route", readErr)

		require.Equal(t, http.StatusRequestTimeout, rec.Code)
		require.Contains(t, rec.Body.String(), "Timed out reading request body")
		entries := logs.All()
		require.Len(t, entries, 1)
		fields := entries[0].ContextMap()
		require.Equal(t, "middleware.composite_route", fields["component"])
		require.Equal(t, pkghttputil.RequestBodyReadErrorTimeout, fields["error_kind"])
		require.Equal(t, "HTTP/1.1", fields["protocol"])
		require.EqualValues(t, 2048, fields["content_length"])
		require.Equal(t, "gzip", fields["content_encoding"])
		require.Equal(t, false, fields["chunked"])
		require.EqualValues(t, 512, fields["bytes_read"])
		require.EqualValues(t, 250, fields["read_duration_ms"])
		require.NotContains(t, fmt.Sprint(fields), "10.0.0.9")
	})

	t.Run("max bytes preserves local 413 message without warn log", func(t *testing.T) {
		core, logs := observer.New(zap.WarnLevel)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		c.Request = req.WithContext(logger.IntoContext(req.Context(), zap.New(core)))

		AbortWithRequestBodyReadFailure(c, "middleware.composite_route", &http.MaxBytesError{Limit: 1024})

		require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
		require.Contains(t, rec.Body.String(), pkghttputil.RequestBodyTooLargeClientMessage)
		require.Empty(t, logs.All())
	})
}
