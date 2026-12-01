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

// TestGrokStreamTotalLimitBoundaryReportsSizeNotEOFT21 proves that a Grok SSE
// stream longer than the whole-stream cap (grokTestJSONLimit, 256 KiB) without
// response.completed is reported as a size error, not as a clean stream end.
// Filler events use an ignored event type so the 64 KiB text-preview limit is
// not the limit being exercised.
func TestGrokStreamTotalLimitBoundaryReportsSizeNotEOFT21(t *testing.T) {
	filler := `data: {"type":"response.in_progress","padding":"` +
		strings.Repeat("P", 1024) + `"}` + "\n"
	count := grokTestJSONLimit/len(filler) + 8
	body := strings.Repeat(filler, count)
	require.Greater(t, len(body), grokTestJSONLimit, "test setup: stream must exceed the total cap")

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequestWithContext(
		context.Background(), http.MethodPost, "/api/v1/admin/accounts/1/test", nil)

	svc := &AccountTestService{}
	err := svc.streamGrokTestText(c, strings.NewReader(body), "test-token")

	require.Error(t, err)
	require.Equal(t, "Grok test stream is too large", err.Error(),
		"over-cap stream must not be reported as ended before response.completed")
	require.NotContains(t, recorder.Body.String(), `"type":"content"`)
}

// TestGrokStreamCleanEOFWithinTotalLimitKeepsEndedErrorT21 keeps the clean EOF
// path unchanged: a short stream that ends without response.completed still
// reports "stream ended before response.completed".
func TestGrokStreamCleanEOFWithinTotalLimitKeepsEndedErrorT21(t *testing.T) {
	body := `data: {"type":"response.in_progress"}` + "\n"

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequestWithContext(
		context.Background(), http.MethodPost, "/api/v1/admin/accounts/1/test", nil)

	svc := &AccountTestService{}
	err := svc.streamGrokTestText(c, strings.NewReader(body), "test-token")

	require.Error(t, err)
	require.Equal(t, "Grok stream ended before response.completed", err.Error())
}
