//go:build unit

package routes

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/iotest"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	servermiddleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

type compositeCancelOnReadErr struct {
	err    error
	cancel context.CancelFunc
}

func (r compositeCancelOnReadErr) Read([]byte) (int, error) {
	r.cancel()
	return 0, r.err
}

func TestCompositeRoutingClassifiesRequestBodyReadFailures(t *testing.T) {
	gin.SetMode(gin.TestMode)
	deadlineErr := &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}
	groupID := int64(801)
	key := &service.APIKey{
		ID: 1, UserID: 1, GroupID: &groupID,
		Group: &service.Group{
			ID:                   groupID,
			Platform:             service.PlatformComposite,
			Status:               service.StatusActive,
			AllowImageGeneration: true,
		},
	}

	endpoints := []struct {
		name string
		mw   gin.HandlerFunc
		path string
	}{
		{
			name: "composite_json",
			mw:   resolveCompositeJSON(nil, service.CompositeRouteEndpointResponses, func(c *gin.Context) { c.Status(http.StatusOK) }),
			path: "/v1/responses",
		},
		{
			name: "composite_images",
			mw:   resolveCompositeImages(nil, func(c *gin.Context) { c.Status(http.StatusOK) }),
			path: "/v1/images/generations",
		},
	}

	for _, ep := range endpoints {
		t.Run(ep.name, func(t *testing.T) {
			for _, tc := range []struct {
				name       string
				readErr    error
				cancelCtx  bool
				wantStatus int
				wantBody   string
				wantKind   string
				wantLog    bool
			}{
				{
					name:       "http1_read_timeout_wins_over_ctx_cancel",
					readErr:    deadlineErr,
					cancelCtx:  true,
					wantStatus: http.StatusRequestTimeout,
					wantBody:   "Timed out reading request body",
					wantKind:   pkghttputil.RequestBodyReadErrorTimeout,
					wantLog:    true,
				},
				{
					name:       "client_disconnect_returns_empty_499",
					readErr:    io.ErrUnexpectedEOF,
					cancelCtx:  true,
					wantStatus: pkghttputil.StatusClientClosedRequest,
					wantBody:   "",
					wantKind:   pkghttputil.RequestBodyReadErrorClientDisconnect,
					wantLog:    true,
				},
				{
					name:       "max_bytes_returns_local_413_without_log",
					readErr:    &http.MaxBytesError{Limit: 1024},
					wantStatus: http.StatusRequestEntityTooLarge,
					wantBody:   pkghttputil.RequestBodyTooLargeClientMessage,
					wantLog:    false,
				},
				{
					name:       "truncated_body_returns_400",
					readErr:    io.ErrUnexpectedEOF,
					wantStatus: http.StatusBadRequest,
					wantBody:   "Failed to read request body",
					wantKind:   pkghttputil.RequestBodyReadErrorTruncated,
					wantLog:    true,
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					core, logs := observer.New(zap.WarnLevel)
					router := gin.New()
					router.POST(ep.path, func(c *gin.Context) {
						c.Set(string(servermiddleware.ContextKeyAPIKey), key)
						c.Next()
					}, ep.mw)

					ctx, cancel := context.WithCancel(logger.IntoContext(context.Background(), zap.New(core)))
					defer cancel()
					failing := iotest.ErrReader(tc.readErr)
					if tc.cancelCtx {
						failing = compositeCancelOnReadErr{err: tc.readErr, cancel: cancel}
					}
					body := io.MultiReader(strings.NewReader(`{"model":"secret-payload"`), failing)
					req := httptest.NewRequest(http.MethodPost, ep.path, body).WithContext(ctx)
					req.ContentLength = 2048
					rec := httptest.NewRecorder()
					router.ServeHTTP(rec, req)

					require.Equal(t, tc.wantStatus, rec.Code, rec.Body.String())
					if tc.wantBody == "" {
						require.Empty(t, rec.Body.String())
					} else {
						require.Contains(t, rec.Body.String(), tc.wantBody)
					}
					entries := logs.All()
					if !tc.wantLog {
						require.Empty(t, entries)
						return
					}
					require.Len(t, entries, 1)
					fields := entries[0].ContextMap()
					require.Equal(t, "middleware.composite_route", fields["component"])
					require.Equal(t, tc.wantKind, fields["error_kind"])
					require.Equal(t, "HTTP/1.1", fields["protocol"])
					require.EqualValues(t, 2048, fields["content_length"])
					require.Equal(t, "identity", fields["content_encoding"])
					require.Equal(t, false, fields["chunked"])
					require.Contains(t, fields, "bytes_read")
					require.Contains(t, fields, "read_duration_ms")
					require.NotContains(t, fmt.Sprint(fields), "secret-payload")
				})
			}
		})
	}
}
