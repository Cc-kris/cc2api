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
	"strings"
	"testing"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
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

func TestHandleGoogleRequestBodyReadError(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const geminiPath = "/v1beta/models/gemini-2.5-pro:generateContent"
	deadlineErr := &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}

	t.Run("direct_helper_branches", func(t *testing.T) {
		for _, tc := range []struct {
			name             string
			cancelled        bool
			readErr          error
			wantHandled      bool
			wantStatus       int
			wantEmptyBody    bool
			wantGoogleStatus string
			wantMessagePart  string
			wantRetryAfter   string
		}{
			{
				name:             "zero_byte_pre_canceled_returns_499_CANCELLED_json",
				cancelled:        true,
				readErr:          &pkghttputil.RequestBodyReadError{Kind: pkghttputil.RequestBodyReadClientDisconnected, BytesRead: 0, Err: context.Canceled},
				wantHandled:      true,
				wantStatus:       statusClientClosedRequest,
				wantGoogleStatus: "CANCELLED",
			},
			{
				name:          "partial_bytes_canceled_returns_empty_499",
				cancelled:     true,
				readErr:       &pkghttputil.RequestBodyReadError{Kind: pkghttputil.RequestBodyReadClientDisconnected, BytesRead: 18, Err: context.Canceled},
				wantHandled:   true,
				wantStatus:    statusClientClosedRequest,
				wantEmptyBody: true,
			},
			{
				name:             "read_timeout_408_falls_through_to_google_DEADLINE_EXCEEDED",
				cancelled:        true,
				readErr:          &pkghttputil.RequestBodyReadError{Kind: pkghttputil.RequestBodyReadTimeout, BytesRead: 12, Err: deadlineErr},
				wantHandled:      false,
				wantStatus:       http.StatusRequestTimeout,
				wantGoogleStatus: "DEADLINE_EXCEEDED",
				wantMessagePart:  "Timed out reading request body",
			},
			{
				name:            "max_bytes_413_falls_through_to_google_limit_message",
				cancelled:       true,
				readErr:         &pkghttputil.RequestBodyReadError{Kind: pkghttputil.RequestBodyReadFailed, BytesRead: 1024, Err: &http.MaxBytesError{Limit: 1024}},
				wantHandled:     false,
				wantStatus:      http.StatusRequestEntityTooLarge,
				wantMessagePart: pkghttputil.RequestBodyTooLargeClientMessage,
			},
			{
				name:             "memory_budget_503_returns_google_503_with_retry_after",
				cancelled:        true,
				readErr:          pkghttputil.ErrRequestBodyMemoryBudget,
				wantHandled:      true,
				wantStatus:       http.StatusServiceUnavailable,
				wantGoogleStatus: "INTERNAL",
				wantMessagePart:  "Request body buffering capacity is exhausted",
				wantRetryAfter:   "1",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if tc.cancelled {
					cancel()
				}
				c.Request = httptest.NewRequest(http.MethodPost, geminiPath, nil).WithContext(ctx)

				handled := handleGoogleRequestBodyReadError(c, nil, tc.readErr)
				require.Equal(t, tc.wantHandled, handled)
				require.Equal(t, tc.wantHandled, c.IsAborted())
				if !handled {
					status, message := requestBodyReadFailure(nil, c.Request, tc.readErr)
					googleErrorWithType(c, status, "invalid_request_error", "", message)
				}

				require.Equal(t, tc.wantStatus, c.Writer.Status(), rec.Body.String())
				if tc.wantEmptyBody {
					require.Zero(t, rec.Body.Len())
					return
				}
				body := rec.Body.String()
				require.True(t, gjson.Valid(body), "expected JSON error body, got %q", body)
				require.EqualValues(t, tc.wantStatus, gjson.Get(body, "error.code").Int())
				if tc.wantGoogleStatus != "" {
					require.Equal(t, tc.wantGoogleStatus, gjson.Get(body, "error.status").String())
				}
				if tc.wantMessagePart != "" {
					require.Contains(t, gjson.Get(body, "error.message").String(), tc.wantMessagePart)
				}
				if tc.wantRetryAfter != "" {
					require.Equal(t, tc.wantRetryAfter, rec.Header().Get("Retry-After"))
				}
			})
		}
	})

	t.Run("gemini_v1beta_models_end_to_end_body_read_branches", func(t *testing.T) {
		groupID := int64(14201)
		geminiKey := &service.APIKey{
			ID: 14202, UserID: 14203, GroupID: &groupID,
			User:  &service.User{ID: 14203},
			Group: &service.Group{ID: groupID, Platform: service.PlatformGemini},
		}

		for _, tc := range []struct {
			name             string
			setupReq         func(ctx context.Context, cancel context.CancelFunc) *http.Request
			wantStatus       int
			wantEmptyBody    bool
			wantGoogleStatus string
			wantMessagePart  string
			wantRetryAfter   string
		}{
			{
				name: "zero_byte_pre_canceled",
				setupReq: func(ctx context.Context, cancel context.CancelFunc) *http.Request {
					cancel()
					return httptest.NewRequest(http.MethodPost, geminiPath, strings.NewReader(`{"contents":[]}`)).WithContext(ctx)
				},
				wantStatus:       statusClientClosedRequest,
				wantGoogleStatus: "CANCELLED",
			},
			{
				name: "partial_bytes_canceled",
				setupReq: func(ctx context.Context, cancel context.CancelFunc) *http.Request {
					body := io.MultiReader(strings.NewReader(`{"contents":[`), googleBodyReadErrReader{err: context.Canceled, cancel: cancel})
					return httptest.NewRequest(http.MethodPost, geminiPath, body).WithContext(ctx)
				},
				wantStatus:    statusClientClosedRequest,
				wantEmptyBody: true,
			},
			{
				name: "read_timeout_408",
				setupReq: func(ctx context.Context, cancel context.CancelFunc) *http.Request {
					body := io.MultiReader(strings.NewReader(`{"contents":[`), googleBodyReadErrReader{err: deadlineErr, cancel: cancel})
					return httptest.NewRequest(http.MethodPost, geminiPath, body).WithContext(ctx)
				},
				wantStatus:       http.StatusRequestTimeout,
				wantGoogleStatus: "DEADLINE_EXCEEDED",
				wantMessagePart:  "Timed out reading request body",
			},
			{
				name: "max_bytes_413",
				setupReq: func(ctx context.Context, _ context.CancelFunc) *http.Request {
					body := io.MultiReader(strings.NewReader(`{"contents":[`), googleBodyReadErrReader{err: &http.MaxBytesError{Limit: 1024}})
					return httptest.NewRequest(http.MethodPost, geminiPath, body).WithContext(ctx)
				},
				wantStatus:      http.StatusRequestEntityTooLarge,
				wantMessagePart: pkghttputil.RequestBodyTooLargeClientMessage,
			},
			{
				name: "memory_budget_503",
				setupReq: func(ctx context.Context, _ context.CancelFunc) *http.Request {
					body := googleBodyReadErrReader{err: pkghttputil.ErrRequestBodyMemoryBudget}
					return httptest.NewRequest(http.MethodPost, geminiPath, body).WithContext(ctx)
				},
				wantStatus:       http.StatusServiceUnavailable,
				wantGoogleStatus: "INTERNAL",
				wantMessagePart:  "Request body buffering capacity is exhausted",
				wantRetryAfter:   "1",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				c.Request = tc.setupReq(ctx, cancel)
				c.Params = gin.Params{{Key: "modelAction", Value: "gemini-2.5-pro:generateContent"}}
				c.Set(string(middleware.ContextKeyAPIKey), geminiKey)
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: geminiKey.UserID, Concurrency: 1})

				(&GatewayHandler{}).GeminiV1BetaModels(c)

				require.Equal(t, tc.wantStatus, c.Writer.Status(), rec.Body.String())
				if tc.wantEmptyBody {
					require.Zero(t, rec.Body.Len())
					return
				}
				body := rec.Body.String()
				require.True(t, gjson.Valid(body), "expected JSON error body, got %q", body)
				require.EqualValues(t, tc.wantStatus, gjson.Get(body, "error.code").Int())
				if tc.wantGoogleStatus != "" {
					require.Equal(t, tc.wantGoogleStatus, gjson.Get(body, "error.status").String())
				}
				if tc.wantMessagePart != "" {
					require.Contains(t, gjson.Get(body, "error.message").String(), tc.wantMessagePart)
				}
				if tc.wantRetryAfter != "" {
					require.Equal(t, tc.wantRetryAfter, rec.Header().Get("Retry-After"))
				}
			})
		}
	})
}

type googleBodyReadErrReader struct {
	err    error
	cancel context.CancelFunc
}

func (r googleBodyReadErrReader) Read([]byte) (int, error) {
	if r.cancel != nil {
		r.cancel()
	}
	return 0, r.err
}
