package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Exercise the HTTP error writer separately from the WS service forwarding test.
func TestEnsureForwardErrorResponse_AfterOutputWritesSingleResponsesFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, EndpointResponses, nil)

	_, err := c.Writer.WriteString("event: response.output_text.delta\ndata: " + `{"type":"response.output_text.delta","delta":"hi"}` + "\n\n")
	require.NoError(t, err)
	c.Writer.Flush()

	h := &OpenAIGatewayHandler{}
	require.True(t, h.ensureForwardErrorResponse(c, true))
	body := w.Body.String()
	require.Equal(t, 1, strings.Count(body, `"delta":"hi"`))
	require.Equal(t, 1, strings.Count(body, `"type":"response.failed"`))
	require.NotContains(t, body, "response.completed")
}
