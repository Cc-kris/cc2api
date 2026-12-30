//go:build unit

package service

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIImagesJSONKeepalive_HeartbeatsThenDeliversFinalJSON(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", nil)
	stop := StartOpenAIImagesJSONKeepalive(c, 5*time.Millisecond)
	defer stop()

	time.Sleep(20 * time.Millisecond)
	require.True(t, StopOpenAIImagesJSONKeepaliveCommitted(c), "a heartbeat must have committed the status")
	c.Writer.WriteHeader(http.StatusOK)
	_, _ = c.Writer.Write([]byte(`{"created":1710000000,"data":[{"b64_json":"aW1hZ2U="}]}`))
	c.Writer.Flush()

	require.Equal(t, http.StatusOK, rec.Code)
	require.True(t, gjson.Valid(rec.Body.String()), rec.Body.String())
	require.Equal(t, "aW1hZ2U=", gjson.Get(rec.Body.String(), "data.0.b64_json").String())
}

func TestOpenAIImagesJSONKeepalive_FastErrorPreservesStatus(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", nil)
	stop := StartOpenAIImagesJSONKeepalive(c, time.Second)
	defer stop()

	wrote := writeOpenAIImagesUpstreamErrorResponse(c, &OpenAIImagesUpstreamError{
		StatusCode: http.StatusBadRequest,
		ErrorType:  "invalid_request_error",
		Message:    "invalid size",
	})
	require.True(t, wrote)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.False(t, rec.Flushed)
	require.Equal(t, "invalid size", gjson.Get(rec.Body.String(), "error.message").String())
}

func TestOpenAIImagesJSONKeepalive_CodexLateErrorPreservesStatus(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, path := range []string{"/v1/images/generations", "/v1/images/edits"} {
		t.Run(path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, path, nil)
			c.Request.Header.Set("X-Codex-Image-Turn-Id", "native-image-turn")
			stop := StartOpenAIImagesJSONKeepalive(c, 5*time.Millisecond)
			defer stop()

			// Reproduce an error arriving after a normal heartbeat would have
			// committed HTTP 200. Native Codex must see the real error status.
			time.Sleep(20 * time.Millisecond)
			wrote := writeOpenAIImagesUpstreamErrorResponse(c, &OpenAIImagesUpstreamError{
				StatusCode: http.StatusTooManyRequests,
				ErrorType:  "rate_limit_error",
				Code:       "image_rate_limit",
				Message:    "image quota exceeded",
			})
			require.True(t, wrote)
			require.Equal(t, http.StatusTooManyRequests, rec.Code)
			require.False(t, rec.Flushed)
			require.Equal(t, "image_rate_limit", gjson.Get(rec.Body.String(), "error.code").String())
			require.Equal(t, "image quota exceeded", gjson.Get(rec.Body.String(), "error.message").String())
			require.False(t, OpenAIImagesJSONKeepalivePresent(c), "native clients must not install a heartbeat writer")
		})
	}
}

func TestOpenAIImagesJSONKeepalive_LateErrorRemainsJSON(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", nil)
	stop := StartOpenAIImagesJSONKeepalive(c, 5*time.Millisecond)
	defer stop()

	time.Sleep(20 * time.Millisecond)
	require.Equal(t, http.StatusOK, c.Writer.Status(), "an ordinary client keeps the committed status")
	wrote := writeOpenAIImagesUpstreamErrorResponse(c, &OpenAIImagesUpstreamError{
		StatusCode: http.StatusTooManyRequests,
		ErrorType:  "rate_limit_error",
		Code:       "image_rate_limit",
		Message:    "image quota exceeded",
	})
	require.True(t, wrote)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "image_rate_limit", gjson.Get(rec.Body.String(), "error.code").String())
	require.Equal(t, "image quota exceeded", gjson.Get(rec.Body.String(), "error.message").String())
}
