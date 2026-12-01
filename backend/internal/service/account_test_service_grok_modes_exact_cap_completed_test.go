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

// TestGrokStreamExactTotalCapWithCompletedSucceeds pins the boundary branch the
// other cap tests leave open: a stream whose length is exactly grokTestJSONLimit
// and whose final line is response.completed must succeed. It must not be
// reported as "exceeds total size limit" or "ended before response.completed".
//
// Byte layout (sums to grokTestJSONLimit exactly, asserted below):
//   - head:  one output_text.delta line carrying "ok", so a content event exists.
//   - pad:   blank lines ("\n"), skipped by the parser, filling the gap.
//   - tail:  the response.completed line, ending in "\n" as the last byte of the
//     stream. bufio.Scanner only emits a final token once it sees that newline,
//     and the limiter never has to probe past the cap.
func TestGrokStreamExactTotalCapWithCompletedSucceeds(t *testing.T) {
	head := `data: {"type":"response.output_text.delta","delta":"ok"}` + "\n"
	tail := `data: {"type":"response.completed"}` + "\n"
	pad := grokTestJSONLimit - len(head) - len(tail)
	require.Greater(t, pad, 0, "test setup: head and tail must fit inside the cap")
	body := head + strings.Repeat("\n", pad) + tail
	require.Equal(t, grokTestJSONLimit, len(body), "test setup: body must be exactly the total cap")

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequestWithContext(
		context.Background(), http.MethodPost, "/api/v1/admin/accounts/1/test", nil)

	svc := &AccountTestService{}
	err := svc.streamGrokTestText(c, strings.NewReader(body), "test-token")

	require.NoError(t, err, "exact-cap stream with response.completed must succeed")
	require.Contains(t, recorder.Body.String(), `"type":"content"`)
	require.Contains(t, recorder.Body.String(), `"text":"ok"`)
	require.NotContains(t, recorder.Body.String(), "exceeds total size limit")
	require.NotContains(t, recorder.Body.String(), "ended before response.completed")
}
