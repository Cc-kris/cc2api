package middleware

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRequestBodyMemoryRejectsOverloadAndReleasesAfterHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	held := make(chan struct{})
	release := make(chan struct{})
	router.POST("/v1/responses", RequestBodyLimit(2048, pkghttputil.NewBodyMemoryBudget(1024)), func(c *gin.Context) {
		_, err := pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
		if RejectRequestBodyMemoryOverload(c, err) {
			return
		}
		if err != nil {
			c.AbortWithStatus(http.StatusBadRequest)
			return
		}
		if c.Query("hold") == "1" {
			close(held)
			<-release
		}
		c.Status(http.StatusNoContent)
	})
	request := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(strings.Repeat("x", 700))))
		return w
	}
	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() { firstDone <- request("/v1/responses?hold=1") }()
	releaseHeld := sync.OnceFunc(func() { close(release) })
	defer releaseHeld()
	select {
	case <-held:
	case <-time.After(5 * time.Second):
		t.Fatal("first request did not reach handler")
	}
	w := request("/v1/responses")
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	require.Equal(t, "1", w.Header().Get("Retry-After"))
	releaseHeld()
	select {
	case first := <-firstDone:
		require.Equal(t, http.StatusNoContent, first.Code)
	case <-time.After(5 * time.Second):
		t.Fatal("held request did not finish")
	}
	require.Equal(t, http.StatusNoContent, request("/v1/responses").Code)
}

func TestRejectRequestBodyMemoryOverloadProtocolFormats(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name string
		path string
		want func(t *testing.T, body []byte)
	}{
		{
			name: "openai",
			path: "/v1/responses",
			want: func(t *testing.T, body []byte) {
				var payload map[string]any
				require.NoError(t, json.Unmarshal(body, &payload))
				_, hasTopType := payload["type"]
				require.False(t, hasTopType)
				errObj := payload["error"].(map[string]any)
				require.Equal(t, "server_error", errObj["type"])
				require.Contains(t, errObj["message"], "Request body buffering capacity is exhausted")
			},
		},
		{
			name: "anthropic",
			path: "/v1/messages",
			want: func(t *testing.T, body []byte) {
				var payload map[string]any
				require.NoError(t, json.Unmarshal(body, &payload))
				require.Equal(t, "error", payload["type"])
				errObj := payload["error"].(map[string]any)
				require.Equal(t, "api_error", errObj["type"])
				require.Contains(t, errObj["message"], "Request body buffering capacity is exhausted")
			},
		},
		{
			name: "google",
			path: "/v1beta/models/gemini-2.5-pro:generateContent",
			want: func(t *testing.T, body []byte) {
				var payload map[string]any
				require.NoError(t, json.Unmarshal(body, &payload))
				errObj := payload["error"].(map[string]any)
				require.EqualValues(t, http.StatusServiceUnavailable, errObj["code"])
				require.NotEmpty(t, errObj["status"])
				require.Contains(t, errObj["message"], "Request body buffering capacity is exhausted")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			ctx, cancel := context.WithCancel(context.Background())
			cancel() // Deterministic overload must still produce 503 rather than 499.
			c.Request = httptest.NewRequest(http.MethodPost, tc.path, nil).WithContext(ctx)

			require.True(t, RejectRequestBodyReadError(c, "test", pkghttputil.ErrRequestBodyMemoryBudget))
			require.True(t, c.IsAborted())
			require.Equal(t, http.StatusServiceUnavailable, rec.Code)
			require.Equal(t, "1", rec.Header().Get("Retry-After"))
			tc.want(t, rec.Body.Bytes())
		})
	}
}
