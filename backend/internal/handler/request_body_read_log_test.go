//go:build unit

package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func recordGoogleFormatOpsError(t *testing.T, handle gin.HandlerFunc) *service.OpsInsertErrorLogInput {
	t.Helper()
	gin.SetMode(gin.TestMode)
	captured := make(chan *service.OpsInsertErrorLogInput, 1)
	repo := &opsErrorLoggerRepoStub{
		insertErrorLogFn: func(ctx context.Context, input *service.OpsInsertErrorLogInput) (int64, error) {
			captured <- input
			return 1, nil
		},
	}
	ops := service.NewOpsService(repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	router := gin.New()
	router.Use(OpsErrorLoggerMiddleware(ops))
	router.POST("/v1beta/cachedContents", handle)

	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1beta/cachedContents", nil))

	select {
	case entry := <-captured:
		return entry
	case <-time.After(time.Second):
		t.Fatal("timeout waiting for ops error log")
		return nil
	}
}

func TestRequestBodyReadFailureLogsWithoutPayload(t *testing.T) {
	log, logs := newObservedLogger(t)
	log = log.With(zap.String("component", "handler.openai_gateway.responses"))
	req, err := http.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader("secret-payload-marker"))
	require.NoError(t, err)
	req.Header.Set("Content-Encoding", "gzip")
	req.ContentLength = 21

	readErr := &pkghttputil.RequestBodyReadError{
		Err:       errors.New(`decode Content-Encoding "gzip": unexpected EOF secret-payload-marker 10.0.0.1`),
		BytesRead: 12,
		Elapsed:   45 * time.Millisecond,
	}
	status, message := requestBodyReadFailure(log, req, readErr)

	require.Equal(t, http.StatusBadRequest, status)
	require.Equal(t, "Failed to read request body", message)
	entries := logs.All()
	require.Len(t, entries, 1)
	require.Equal(t, "read request body failed", entries[0].Message)
	fields := entries[0].ContextMap()
	require.Equal(t, "handler.openai_gateway.responses", fields["component"])
	require.Equal(t, "decode_content_encoding", fields["error_kind"])
	require.Equal(t, "HTTP/1.1", fields["protocol"])
	require.Equal(t, "gzip", fields["content_encoding"])
	require.EqualValues(t, 21, fields["content_length"])
	require.Equal(t, false, fields["chunked"])
	require.EqualValues(t, 12, fields["bytes_read"])
	require.EqualValues(t, 45, fields["read_duration_ms"])
	require.NotContains(t, entries[0].Message+fmt.Sprint(fields), "secret-payload-marker")
	require.NotContains(t, entries[0].Message+fmt.Sprint(fields), "10.0.0.1")
}

func TestRequestBodyReadFailureKeepsBodyLimitMessageWithoutLogging(t *testing.T) {
	log, logs := newObservedLogger(t)
	status, message := requestBodyReadFailure(log, nil, &http.MaxBytesError{Limit: 2 << 20})
	require.Equal(t, http.StatusRequestEntityTooLarge, status)
	require.Equal(t, buildBodyTooLargeMessage(2<<20), message)
	require.Equal(t, pkghttputil.RequestBodyTooLargeClientMessage, message)
	require.Empty(t, logs.All())
}

// cancelOnReadErr models net/http on HTTP/1: a failed body read cancels the
// request context before the error reaches the handler.
type cancelOnReadErr struct {
	err    error
	cancel context.CancelFunc
}

func (r cancelOnReadErr) Read([]byte) (int, error) {
	r.cancel()
	return 0, r.err
}

// The Anthropic /v1/messages handler reads the full body before it knows the
// model or account. A failed read must report why instead of a generic 400.
func TestGatewayMessagesClassifiesRequestBodyReadFailures(t *testing.T) {
	gin.SetMode(gin.TestMode)
	deadlineErr := &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}

	tests := []struct {
		name        string
		readErr     error
		cancelCtx   bool
		wantStatus  int
		wantMessage string
	}{
		{"h2 read timeout", deadlineErr, false, http.StatusRequestTimeout, "Timed out reading request body"},
		// net/http cancels the request context when an HTTP/1 read deadline
		// fires; this is still a timeout, not a client that went away.
		{"http1 read timeout", deadlineErr, true, http.StatusRequestTimeout, "Timed out reading request body"},
		// A client that went away gets no body, matching the failover path.
		{"client disconnect", io.ErrUnexpectedEOF, true, 499, ""},
		{"truncated body", io.ErrUnexpectedEOF, false, http.StatusBadRequest, "Failed to read request body"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			failing := iotest.ErrReader(tc.readErr)
			if tc.cancelCtx {
				failing = cancelOnReadErr{err: tc.readErr, cancel: cancel}
			}
			body := io.MultiReader(strings.NewReader(`{"model":"claude-sonnet-4-5","messages":[`), failing)
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", body).WithContext(ctx)
			req.ContentLength = 1 << 20
			c.Request = req
			groupID := int64(1)
			c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 1, UserID: 1, GroupID: &groupID})
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1, Concurrency: 1})

			(&GatewayHandler{}).Messages(c)

			require.Equal(t, tc.wantStatus, c.Writer.Status())
			if tc.wantMessage == "" {
				require.Empty(t, rec.Body.String())
				return
			}
			var resp struct {
				Type  string `json:"type"`
				Error struct {
					Type    string `json:"type"`
					Message string `json:"message"`
				} `json:"error"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
			require.Equal(t, "error", resp.Type)
			require.Equal(t, "invalid_request_error", resp.Error.Type)
			require.Equal(t, tc.wantMessage, resp.Error.Message)
		})
	}
}

// Google-format errors carry no type field; body read failures must still be
// attributed to the client request rather than the platform, and map 408 to DEADLINE_EXCEEDED.
func TestGeminiRequestBodyReadTimeoutClassifiedAsClient(t *testing.T) {
	entry := recordGoogleFormatOpsError(t, func(c *gin.Context) {
		c.Request.Body = io.NopCloser(iotest.ErrReader(&net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}))
		readGeminiCachedContentBody(c)
	})
	require.Equal(t, http.StatusRequestTimeout, entry.StatusCode)
	require.Equal(t, "invalid_request_error", entry.ErrorType)
	require.Equal(t, "request", entry.ErrorPhase)
	require.Equal(t, "client", entry.ErrorOwner)
	require.Equal(t, "P3", entry.Severity)
	require.Contains(t, entry.ErrorBody, "DEADLINE_EXCEEDED")
}

// Verify all 6 newly wired handlers classify HTTP/1 read timeouts (408 even with
// canceled ctx), client disconnects (499), and size limits (413 local message)
// while emitting payload-free structured diagnostics.
func TestRequestBodyReadClassificationAcrossSixNewlyWiredHandlers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	deadlineErr := &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}
	groupID := int64(1)
	openaiKey := &service.APIKey{
		ID: 1, UserID: 1, GroupID: &groupID,
		User:  &service.User{ID: 1},
		Group: &service.Group{ID: groupID, Platform: service.PlatformOpenAI, AllowImageGeneration: true},
	}
	geminiKey := &service.APIKey{
		ID: 1, UserID: 1, GroupID: &groupID,
		User:  &service.User{ID: 1},
		Group: &service.Group{ID: groupID, Platform: service.PlatformGemini},
	}
	grokKey := &service.APIKey{
		ID: 1, UserID: 1, GroupID: &groupID,
		User:  &service.User{ID: 1},
		Group: &service.Group{ID: groupID, Platform: service.PlatformGrok},
	}

	openAIHandler := &OpenAIGatewayHandler{
		gatewayService:      &service.OpenAIGatewayService{},
		billingCacheService: &service.BillingCacheService{},
		apiKeyService:       &service.APIKeyService{},
		concurrencyHelper:   &ConcurrencyHelper{concurrencyService: service.NewConcurrencyService(nil)},
	}
	imageTaskStore := &asyncImageMemoryStore{tasks: make(map[string]*service.ImageTaskRecord)}
	imageTaskHandler := &AsyncImageHandler{
		tasks:   service.NewImageTaskServiceWithUploader(imageTaskStore, nil, time.Hour, time.Minute),
		execute: func(string, *gin.Context) {},
	}

	handlers := []struct {
		name      string
		path      string
		apiKey    *service.APIKey
		invoke    func(c *gin.Context)
		wantGStat bool
	}{
		{
			name:   "gemini_cached_contents",
			path:   "/v1beta/cachedContents",
			apiKey: geminiKey,
			invoke: func(c *gin.Context) {
				readGeminiCachedContentBody(c)
			},
			wantGStat: true,
		},
		{
			name:   "gemini_v1beta",
			path:   "/v1beta/models/gemini-2.5-pro:generateContent",
			apiKey: geminiKey,
			invoke: func(c *gin.Context) {
				c.Params = gin.Params{{Key: "modelAction", Value: "gemini-2.5-pro:generateContent"}}
				(&GatewayHandler{}).GeminiV1BetaModels(c)
			},
			wantGStat: true,
		},
		{
			name:   "grok_media",
			path:   "/v1/videos/generations",
			apiKey: grokKey,
			invoke: func(c *gin.Context) {
				openAIHandler.handleGrokMedia(c, service.GrokMediaEndpointVideosGenerations, "")
			},
		},
		{
			name:   "image_task",
			path:   "/v1/images/generations",
			apiKey: openaiKey,
			invoke: func(c *gin.Context) {
				imageTaskHandler.Submit(c)
			},
		},
		{
			name:   "openai_alpha_search",
			path:   "/v1/alpha/search",
			apiKey: openaiKey,
			invoke: func(c *gin.Context) {
				openAIHandler.AlphaSearch(c)
			},
		},
		{
			name:   "openai_embeddings",
			path:   "/v1/embeddings",
			apiKey: openaiKey,
			invoke: func(c *gin.Context) {
				openAIHandler.Embeddings(c)
			},
		},
	}

	for _, h := range handlers {
		t.Run(h.name, func(t *testing.T) {
			// 1. HTTP/1 read timeout with canceled ctx must return 408 (never 499) and log structured fields.
			t.Run("http1_read_timeout", func(t *testing.T) {
				log, logs := newObservedLogger(t)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				ctx, cancel := context.WithCancel(logger.IntoContext(context.Background(), log))
				defer cancel()
				body := io.MultiReader(strings.NewReader(`{"secret":"payload"`), cancelOnReadErr{err: deadlineErr, cancel: cancel})
				req := httptest.NewRequest(http.MethodPost, h.path, body).WithContext(ctx)
				req.ContentLength = 4096
				c.Request = req
				c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1, Concurrency: 1})

				h.invoke(c)

				require.Equal(t, http.StatusRequestTimeout, c.Writer.Status(), rec.Body.String())
				require.Contains(t, rec.Body.String(), "Timed out reading request body")
				if h.wantGStat {
					require.Contains(t, rec.Body.String(), "DEADLINE_EXCEEDED")
				}
				entries := logs.All()
				require.Len(t, entries, 1)
				fields := entries[0].ContextMap()
				require.NotEmpty(t, fields["component"])
				require.Equal(t, pkghttputil.RequestBodyReadErrorTimeout, fields["error_kind"])
				require.Equal(t, "HTTP/1.1", fields["protocol"])
				require.EqualValues(t, 4096, fields["content_length"])
				require.Equal(t, "identity", fields["content_encoding"])
				require.Equal(t, false, fields["chunked"])
				require.EqualValues(t, len(`{"secret":"payload"`), fields["bytes_read"])
				require.Contains(t, fields, "read_duration_ms")
				require.NotContains(t, fmt.Sprint(fields), "secret")
			})

			// 2. Client disconnect returns 499 with empty body and logs client_disconnect.
			t.Run("client_disconnect", func(t *testing.T) {
				log, logs := newObservedLogger(t)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				ctx, cancel := context.WithCancel(logger.IntoContext(context.Background(), log))
				defer cancel()
				body := io.MultiReader(strings.NewReader(`{"secret":"payload"`), cancelOnReadErr{err: io.ErrUnexpectedEOF, cancel: cancel})
				req := httptest.NewRequest(http.MethodPost, h.path, body).WithContext(ctx)
				req.ContentLength = 4096
				c.Request = req
				c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1, Concurrency: 1})

				h.invoke(c)

				require.Equal(t, statusClientClosedRequest, c.Writer.Status())
				require.Empty(t, rec.Body.String())
				entries := logs.All()
				require.Len(t, entries, 1)
				require.Equal(t, pkghttputil.RequestBodyReadErrorClientDisconnect, entries[0].ContextMap()["error_kind"])
			})

			// 3. MaxBytesError preserves local 413 message without warn logging.
			t.Run("max_bytes_413", func(t *testing.T) {
				log, logs := newObservedLogger(t)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				req := httptest.NewRequest(http.MethodPost, h.path, iotest.ErrReader(&http.MaxBytesError{Limit: 1024})).
					WithContext(logger.IntoContext(context.Background(), log))
				c.Request = req
				c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1, Concurrency: 1})

				h.invoke(c)

				require.Equal(t, http.StatusRequestEntityTooLarge, c.Writer.Status(), rec.Body.String())
				require.Contains(t, rec.Body.String(), pkghttputil.RequestBodyTooLargeClientMessage)
				require.Empty(t, logs.All())
			})

			// 4. Truncated body (uncanceled ctx) returns 400 and logs truncated_body.
			t.Run("truncated_body", func(t *testing.T) {
				log, logs := newObservedLogger(t)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				body := io.MultiReader(strings.NewReader(`{"secret":"payload"`), iotest.ErrReader(io.ErrUnexpectedEOF))
				req := httptest.NewRequest(http.MethodPost, h.path, body).
					WithContext(logger.IntoContext(context.Background(), log))
				req.ContentLength = 4096
				c.Request = req
				c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1, Concurrency: 1})

				h.invoke(c)

				require.Equal(t, http.StatusBadRequest, c.Writer.Status(), rec.Body.String())
				require.Contains(t, rec.Body.String(), "Failed to read request body")
				entries := logs.All()
				require.Len(t, entries, 1)
				fields := entries[0].ContextMap()
				require.Equal(t, pkghttputil.RequestBodyReadErrorTruncated, fields["error_kind"])
				require.NotContains(t, fmt.Sprint(fields), "secret")
			})

			// 5. Unsupported Content-Encoding returns 400 and logs unsupported_content_encoding.
			t.Run("unsupported_content_encoding", func(t *testing.T) {
				log, logs := newObservedLogger(t)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				req := httptest.NewRequest(http.MethodPost, h.path, strings.NewReader(`{"secret":"payload"}`)).
					WithContext(logger.IntoContext(context.Background(), log))
				req.Header.Set("Content-Encoding", "br")
				c.Request = req
				c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1, Concurrency: 1})

				h.invoke(c)

				require.Equal(t, http.StatusBadRequest, c.Writer.Status(), rec.Body.String())
				require.Contains(t, rec.Body.String(), "Failed to read request body")
				entries := logs.All()
				require.Len(t, entries, 1)
				fields := entries[0].ContextMap()
				require.Equal(t, pkghttputil.RequestBodyReadErrorUnsupportedContentEncoding, fields["error_kind"])
				require.Equal(t, "other", fields["content_encoding"])
				require.NotContains(t, fmt.Sprint(fields), "secret")
			})

			// 6. Corrupt gzip body returns 400 and logs decode_content_encoding.
			t.Run("decode_content_encoding", func(t *testing.T) {
				log, logs := newObservedLogger(t)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				req := httptest.NewRequest(http.MethodPost, h.path, strings.NewReader("not-valid-gzip-secret")).
					WithContext(logger.IntoContext(context.Background(), log))
				req.Header.Set("Content-Encoding", "gzip")
				c.Request = req
				c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1, Concurrency: 1})

				h.invoke(c)

				require.Equal(t, http.StatusBadRequest, c.Writer.Status(), rec.Body.String())
				require.Contains(t, rec.Body.String(), "Failed to read request body")
				entries := logs.All()
				require.Len(t, entries, 1)
				fields := entries[0].ContextMap()
				require.Equal(t, pkghttputil.RequestBodyReadErrorDecodeContentEncoding, fields["error_kind"])
				require.Equal(t, "gzip", fields["content_encoding"])
				require.NotContains(t, fmt.Sprint(fields), "secret")
			})
		})
	}
}
