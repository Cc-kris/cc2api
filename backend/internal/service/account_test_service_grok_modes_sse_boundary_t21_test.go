//go:build unit

package service

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// TestT21SSEBoundaryOversizeLine proves that a single SSE line exceeding
// bufio.Scanner's configured 64 KiB buffer is silently classified as
// "stream ended" instead of a size error, because scan.Err() is never checked.
//
// Failure mode: when an upstream Grok response contains a single SSE line
// that exceeds 64 KiB (e.g., a delta with extremely long content, or a
// malformed event), streamGrokTestText returns "Grok stream ended before
// response.completed" instead of "Grok test response is too large" or similar.
//
// This masks the real problem (a line too large to buffer) as a stream
// protocol violation (incomplete response), making the fault harder to debug
// and potentially hiding truncation or malformation at the supplier.
func TestT21SSEBoundaryOversizeLine(t *testing.T) {
	// Construct a single SSE line that exceeds grokTestTextLimit (64 KiB).
	// Use a valid JSON event with a delta field containing junk padding.
	const (
		prefix = `data: {"type":"response.output_text.delta","delta":"`
		suffix = `"}`
		// grokTestTextLimit is 64 << 10 = 65536 bytes
		lineTarget = grokTestTextLimit + 1024 // Create line with 65536 + 1024 = 66560 bytes
	)

	// Calculate how much padding we need in the delta value
	deltaSize := lineTarget - len(prefix) - len(suffix)
	if deltaSize <= 0 {
		t.Fatalf("delta size calculation failed: prefix=%d, suffix=%d, target=%d",
			len(prefix), len(suffix), lineTarget)
	}

	// Build the oversized line
	line := prefix + strings.Repeat("X", deltaSize) + suffix
	if len(line) <= grokTestTextLimit {
		t.Fatalf("line construction failed: got %d bytes, need > %d",
			len(line), grokTestTextLimit)
	}

	// Add newline to make it a valid scanner line
	body := line + "\n"

	// Set up a minimal gin context
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequestWithContext(
		context.Background(), http.MethodPost, "/api/v1/admin/accounts/1/test", nil)

	// Call streamGrokTestText directly with the oversized line
	svc := &AccountTestService{}
	err := svc.streamGrokTestText(c, strings.NewReader(body), "test-token")

	// EXPECTED BEHAVIOR AFTER FIX: returns "Grok test stream read error" instead of
	// misclassifying as a clean stream end. This distinguishes the actual problem
	// (line too large to buffer) from an incomplete response.
	require.Error(t, err)
	require.Equal(t, "Grok test stream read error", err.Error(),
		"oversized SSE line should return read error, not stream-ended")

	// Verify the line actually exceeds the buffer limit
	require.Greater(t, len(line), grokTestTextLimit,
		"test setup: line must exceed grokTestTextLimit")
}

// TestT21SSEBoundaryCorrectBehaviorWithinLimit validates that a line well
// within the limit works correctly, to contrast with the boundary failure.
func TestT21SSEBoundaryCorrectBehaviorWithinLimit(t *testing.T) {
	// Construct an SSE line that is safely within the buffer limit.
	// Leave 256 bytes of margin to avoid scanner boundary issues.
	const (
		prefix = `data: {"type":"response.output_text.delta","delta":"`
		suffix = `"}`
		margin = 256 // Safety margin below the max
	)

	deltaSize := grokTestTextLimit - len(prefix) - len(suffix) - margin
	if deltaSize <= 0 {
		t.Fatalf("delta size calculation failed for within-limit test")
	}

	line := prefix + strings.Repeat("Y", deltaSize) + suffix
	if len(line) >= grokTestTextLimit {
		t.Fatalf("line construction: got %d bytes, must be < %d",
			len(line), grokTestTextLimit)
	}

	// Add completion event after the within-limit delta
	body := line + "\n" + `data: {"type":"response.completed"}` + "\n"

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequestWithContext(
		context.Background(), http.MethodPost, "/api/v1/admin/accounts/1/test", nil)

	svc := &AccountTestService{}
	err := svc.streamGrokTestText(c, strings.NewReader(body), "test-token")

	// Within the limit, the line should parse and emit correctly
	require.NoError(t, err, "line within limit should work")
	require.Contains(t, recorder.Body.String(), `"type":"content"`,
		"event should have been emitted")
	require.Contains(t, recorder.Body.String(),
		strings.Repeat("Y", deltaSize),
		"full delta should be in the response")
}

// TestT21SSEScannerErrIsNotChecked demonstrates the root cause: scan.Err()
// is never inspected, so bufio.ErrTooLong is silently lost.
func TestT21SSEScannerErrIsNotChecked(t *testing.T) {
	// Demonstrate that bufio.Scanner returns false and sets Err when a line
	// exceeds the buffer limit, and that existing code never checks it.

	// Create a scanner with the same buffer config as streamGrokTestText
	const (
		prefix = `data: {"type":"response.output_text.delta","delta":"`
		suffix = `"}`
	)
	deltaSize := grokTestTextLimit + 2048
	line := prefix + strings.Repeat("Z", deltaSize) + suffix + "\n"

	scan := bufio.NewScanner(strings.NewReader(line))
	scan.Buffer(make([]byte, 4096), grokTestTextLimit)

	// Try to scan the oversized line
	result := scan.Scan()
	require.False(t, result, "Scan() should return false for oversized line")
	require.Error(t, scan.Err(), "scan.Err() should report the size error")
	require.True(t, strings.Contains(scan.Err().Error(), "too long"),
		"error should indicate line too long; got %v", scan.Err())

	// The existing code never reaches this error check; it just sees false
	// from Scan() and falls through to "stream ended" at line 304.
	t.Logf("Proof: scan.Err() = %v (would be caught by err := scan.Err())",
		scan.Err())
}
