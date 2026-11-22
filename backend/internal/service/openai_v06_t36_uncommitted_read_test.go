package service

import (
	"errors"
	"io"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// A read failure before any client output or observed usage must return no
// result, write nothing, and not finalize the Anthropic stream.
func TestAnthropicChatFallbackAC102_UncommittedReadErrorReturnsNoResult(t *testing.T) {
	gin.SetMode(gin.TestMode)
	readErr := errors.New("upstream read failed")
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	result, err := streamMessagesAC102(c, io.NopCloser(ac102ReadError{readErr}))
	require.Nil(t, result)
	require.ErrorContains(t, err, "read chat completions stream")
	require.ErrorIs(t, err, readErr)
	var incomplete *MessagesChatStreamIncompleteError
	require.False(t, errors.As(err, &incomplete))
	require.Empty(t, w.Body.String())
	require.Empty(t, w.Header().Get("Content-Type"))
}
