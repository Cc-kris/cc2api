package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestResponsesInputTokensIsClassifiedAsTokenCountRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses/input_tokens", nil)

	require.True(t, isCountTokensRequest(c))
	require.True(t, isTokenCountRequestPath("/responses/input_tokens"))
	require.True(t, isTokenCountRequestPath("/v1/responses/input_tokens"))
	require.True(t, isTokenCountRequestPath("/v1/messages/count_tokens"))
	require.False(t, isTokenCountRequestPath("/v1/responses"))
}

// IgnoreCountTokensErrors defaults to true; it must cover the native Responses
// preflight as well as the Anthropic-compatible count_tokens endpoint, so a
// preflight 404 does not pollute Ops.
func TestOpsIgnoresResponsesInputTokensErrorsByDefault(t *testing.T) {
	ops := &service.OpsService{}
	require.True(t, shouldSkipOpsErrorLog(context.Background(), ops, "not found", "", "/v1/responses/input_tokens"))
	require.True(t, shouldSkipOpsErrorLog(context.Background(), ops, "not found", "", "/responses/input_tokens"))
	require.True(t, shouldSkipOpsErrorLog(context.Background(), ops, "not found", "", "/v1/messages/count_tokens"))
	require.False(t, shouldSkipOpsErrorLog(context.Background(), ops, "not found", "", "/v1/responses"))
}
