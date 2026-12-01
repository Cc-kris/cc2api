//go:build unit

package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// TestGrokTestStreamCapWithoutCompletedIsSizeError feeds exactly the whole-stream
// cap of blank lines (skipped by the parser) with no response.completed event.
// The cap is consumed without a terminal event, so the result must be the explicit
// size-limit error, not the generic clean-EOF "stream ended" message.
func TestGrokTestStreamCapWithoutCompletedIsSizeError(t *testing.T) {
	body := strings.Repeat("\n", grokTestJSONLimit)

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequestWithContext(
		context.Background(), http.MethodPost, "/api/v1/admin/accounts/1/test", nil)

	svc := &AccountTestService{}
	err := svc.streamGrokTestText(c, strings.NewReader(body), "test-token")

	require.Error(t, err)
	require.Equal(t, "Grok test stream exceeds total size limit", err.Error())
}
