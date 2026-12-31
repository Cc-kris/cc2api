//go:build unit

package routes

import (
	"context"
	"encoding/json"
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

type compositeCancelOnCloseBody struct {
	io.Reader
	cancel context.CancelFunc
	closed bool
}

func (b *compositeCancelOnCloseBody) Close() error {
	b.closed = true
	if b.cancel != nil {
		b.cancel()
	}
	return nil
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
		name          string
		mw            gin.HandlerFunc
		path          string
		anthropicWrap bool
	}{
		{
			name: "composite_responses",
			mw:   resolveCompositeJSON(nil, service.CompositeRouteEndpointResponses, func(c *gin.Context) { c.Status(http.StatusOK) }),
			path: "/v1/responses",
		},
		{
			name:          "composite_messages",
			mw:            resolveCompositeJSON(nil, service.CompositeRouteEndpointMessages, func(c *gin.Context) { c.Status(http.StatusOK) }),
			path:          "/v1/messages",
			anthropicWrap: true,
		},
		{
			name:          "composite_count_tokens",
			mw:            resolveCompositeJSON(nil, service.CompositeRouteEndpointCountTokens, func(c *gin.Context) { c.Status(http.StatusOK) }),
			path:          "/v1/messages/count_tokens",
			anthropicWrap: true,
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
				name          string
				readErr       error
				cancelOnRead  bool
				cancelOnClose bool
				wantStatus    int
				wantBody      string
				wantKind      string
				wantLog       bool
			}{
				{
					name:         "http1_read_timeout_wins_over_ctx_cancel",
					readErr:      deadlineErr,
					cancelOnRead: true,
					wantStatus:   http.StatusRequestTimeout,
					wantBody:     "Timed out reading request body",
					wantKind:     pkghttputil.RequestBodyReadErrorTimeout,
					wantLog:      true,
				},
				{
					name:         "client_disconnect_returns_empty_499",
					readErr:      io.ErrUnexpectedEOF,
					cancelOnRead: true,
					wantStatus:   pkghttputil.StatusClientClosedRequest,
					wantBody:     "",
					wantKind:     pkghttputil.RequestBodyReadErrorClientDisconnect,
					wantLog:      true,
				},
				{
					name:         "net_err_closed_without_canceled_ctx_returns_499_without_ops_mark",
					readErr:      net.ErrClosed,
					cancelOnRead: false,
					wantStatus:   pkghttputil.StatusClientClosedRequest,
					wantBody:     "Client closed the connection before the request body was received",
					wantKind:     pkghttputil.RequestBodyReadErrorClientDisconnect,
					wantLog:      true,
				},
				{
					name:       "max_bytes_returns_local_413_without_log",
					readErr:    &http.MaxBytesError{Limit: 1024},
					wantStatus: http.StatusRequestEntityTooLarge,
					wantBody:   pkghttputil.RequestBodyTooLargeClientMessage,
					wantLog:    false,
				},
				{
					name:         "max_bytes_wins_over_canceled_context",
					readErr:      &http.MaxBytesError{Limit: 1024},
					cancelOnRead: true,
					wantStatus:   http.StatusRequestEntityTooLarge,
					wantBody:     pkghttputil.RequestBodyTooLargeClientMessage,
					wantLog:      false,
				},
				{
					name:          "max_bytes_preserved_when_close_cancels_context",
					readErr:       &http.MaxBytesError{Limit: 1024},
					cancelOnClose: true,
					wantStatus:    http.StatusRequestEntityTooLarge,
					wantBody:      pkghttputil.RequestBodyTooLargeClientMessage,
					wantLog:       false,
				},
				{
					name:       "truncated_body_returns_400",
					readErr:    io.ErrUnexpectedEOF,
					wantStatus: http.StatusBadRequest,
					wantBody:   "Failed to read request body",
					wantKind:   pkghttputil.RequestBodyReadErrorTruncated,
					wantLog:    true,
				},
				{
					name:          "truncated_body_preserved_when_close_cancels_context",
					readErr:       io.ErrUnexpectedEOF,
					cancelOnClose: true,
					wantStatus:    http.StatusBadRequest,
					wantBody:      "Failed to read request body",
					wantKind:      pkghttputil.RequestBodyReadErrorTruncated,
					wantLog:       true,
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					core, logs := observer.New(zap.WarnLevel)
					var opsBusinessLimited bool
					var opsBusinessLimitedReason any
					router := gin.New()
					router.POST(ep.path, func(c *gin.Context) {
						c.Set(string(servermiddleware.ContextKeyAPIKey), key)
						c.Next()
						opsBusinessLimited = service.HasOpsClientBusinessLimited(c)
						opsBusinessLimitedReason, _ = c.Get(service.OpsClientBusinessLimitedReasonKey)
					}, ep.mw)

					ctx, cancel := context.WithCancel(logger.IntoContext(context.Background(), zap.New(core)))
					defer cancel()
					failing := iotest.ErrReader(tc.readErr)
					if tc.cancelOnRead {
						failing = compositeCancelOnReadErr{err: tc.readErr, cancel: cancel}
					}
					bodyReader := io.MultiReader(strings.NewReader(`{"model":"secret-payload"`), failing)
					req := httptest.NewRequest(http.MethodPost, ep.path, nil).WithContext(ctx)
					var closeBody *compositeCancelOnCloseBody
					if tc.cancelOnClose {
						closeBody = &compositeCancelOnCloseBody{Reader: bodyReader, cancel: cancel}
						req.Body = closeBody
					} else {
						req.Body = io.NopCloser(bodyReader)
					}
					req.ContentLength = 2048
					rec := httptest.NewRecorder()
					router.ServeHTTP(rec, req)

					if closeBody != nil {
						require.True(t, closeBody.closed)
					}
					require.Equal(t, tc.wantStatus, rec.Code, rec.Body.String())
					if tc.wantStatus == pkghttputil.StatusClientClosedRequest {
						require.False(t, opsBusinessLimited, "499 client disconnect must not be marked business-limited")
					} else {
						require.True(t, opsBusinessLimited, "non-499 composite read error must preserve Ops business-limited mark")
						require.Equal(t, service.OpsClientBusinessLimitedReasonLocalPolicyDenied, opsBusinessLimitedReason)
					}
					if tc.wantBody == "" {
						require.Empty(t, rec.Body.String())
					} else {
						var payload map[string]any
						require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
						if ep.anthropicWrap {
							require.Equal(t, "error", payload["type"], "Anthropic composite endpoint must keep top-level type=error")
						} else {
							_, hasTopType := payload["type"]
							require.False(t, hasTopType, "OpenAI composite endpoint must not add Anthropic top-level type")
						}
						errObj, ok := payload["error"].(map[string]any)
						require.True(t, ok)
						require.Equal(t, "invalid_request_error", errObj["type"])
						require.Equal(t, tc.wantBody, errObj["message"])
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

type stubCompositeGateway struct {
	platform string
}

func (g stubCompositeGateway) ResolveCompositeRoute(ctx context.Context, key *service.APIKey, model, endpoint string) (context.Context, error) {
	return service.WithCompositeRouteDecision(ctx, *key.GroupID, model, service.CompositeRouteDecision{
		Matched:        true,
		TargetPlatform: g.platform,
		UpstreamModel:  model,
		Source:         "route",
	}), nil
}

func TestCompositeRoutingPrereadBodyZeroDoubleChargeAndMemoryOverload(t *testing.T) {
	gin.SetMode(gin.TestMode)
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

	// Budget holds slightly more than one copy of the payload (including EOF probe),
	// so a second reservation in the downstream handler would fail with 503 if
	// composite routing did not hand off *pkghttputil.PrereadBody.
	payload := `{"model":"gpt-5.4","padding":"` + strings.Repeat("x", 600) + `"}`
	budgetLimit := int64(len(payload) + 32)
	for _, tc := range []struct {
		name     string
		path     string
		endpoint string
		images   bool
	}{
		{name: "json_messages", path: "/v1/messages", endpoint: service.CompositeRouteEndpointMessages},
		{name: "json_responses", path: "/v1/responses", endpoint: service.CompositeRouteEndpointResponses},
		{name: "images_generations", path: "/v1/images/generations", endpoint: service.CompositeRouteEndpointImages, images: true},
	} {
		t.Run(tc.name+"/zero_double_charge", func(t *testing.T) {
			budget := pkghttputil.NewBodyMemoryBudget(budgetLimit)
			var downstreamBody []byte
			var sawPreread bool
			next := func(c *gin.Context) {
				_, sawPreread = c.Request.Body.(*pkghttputil.PrereadBody)
				got, err := pkghttputil.ReadLenientJSONRequestBodyWithPrealloc(c.Request, 4096)
				require.NoError(t, err)
				downstreamBody = got
				c.Status(http.StatusOK)
			}
			var mw gin.HandlerFunc
			if tc.images {
				mw = resolveCompositeImages(stubCompositeGateway{platform: service.PlatformOpenAI}, next)
			} else {
				mw = resolveCompositeJSON(stubCompositeGateway{platform: service.PlatformOpenAI}, tc.endpoint, next)
			}
			router := gin.New()
			router.POST(tc.path, servermiddleware.RequestBodyLimit(4096, budget), func(c *gin.Context) {
				c.Set(string(servermiddleware.ContextKeyAPIKey), key)
				c.Next()
			}, mw)

			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(payload))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.True(t, sawPreread, "composite middleware must hand off *pkghttputil.PrereadBody")
			require.Equal(t, payload, string(downstreamBody))
		})

		t.Run(tc.name+"/memory_budget_overload_returns_503", func(t *testing.T) {
			budget := pkghttputil.NewBodyMemoryBudget(32)
			var mw gin.HandlerFunc
			if tc.images {
				mw = resolveCompositeImages(stubCompositeGateway{platform: service.PlatformOpenAI}, func(c *gin.Context) {
					t.Fatal("next handler must not run on budget exhaustion")
				})
			} else {
				mw = resolveCompositeJSON(stubCompositeGateway{platform: service.PlatformOpenAI}, tc.endpoint, func(c *gin.Context) {
					t.Fatal("next handler must not run on budget exhaustion")
				})
			}
			router := gin.New()
			router.POST(tc.path, servermiddleware.RequestBodyLimit(4096, budget), func(c *gin.Context) {
				c.Set(string(servermiddleware.ContextKeyAPIKey), key)
				c.Next()
			}, mw)

			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(payload))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
			require.Equal(t, "1", rec.Header().Get("Retry-After"))
			require.Contains(t, rec.Body.String(), "Request body buffering capacity is exhausted")
			if tc.endpoint == service.CompositeRouteEndpointMessages {
				var resp map[string]any
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
				require.Equal(t, "error", resp["type"])
			}
		})
	}
}
