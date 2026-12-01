//go:build unit

package repository

import (
	"bytes"
	"compress/gzip"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// ac152EncodeGzipError gzip-encodes a synthetic upstream error body.
func ac152EncodeGzipError(t *testing.T, plain string) []byte {
	t.Helper()
	var encoded bytes.Buffer
	zw := gzip.NewWriter(&encoded)
	_, err := zw.Write([]byte(plain))
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	return encoded.Bytes()
}

// TestAC152GzipOpenAIForwardErrorReadLimit mirrors the zstd read-limit case for
// a gzip-encoded 400 body through the real OpenAI Forward path. Under the 512 KiB
// error read limit, the marker reaches the client. Just over the limit, the
// marker is cut off and must not reach the client. The source body must be closed
// exactly once in both cases.
func TestAC152GzipOpenAIForwardErrorReadLimit(t *testing.T) {
	const (
		readLimit = 512 << 10 // OpenAI default upstream error read limit (service package).
		prefix    = `{"error":{"type":"invalid_request_error","code":"bad_value","param":"input","message":"`
		suffix    = `"}}`
	)
	t.Run("under_limit_control_surfaces_marker", func(t *testing.T) {
		const marker = "PUBLIC_MARKER_AC152_GZIP_UNDER"
		decoded := prefix + "short-control " + marker + suffix
		code, body, closed, err := runAC152OpenAIForwardError(t, ac152EncodeGzipError(t, decoded), "gzip")
		require.Error(t, err)
		require.Equal(t, http.StatusBadRequest, code)
		require.Contains(t, body, marker)
		require.Equal(t, 1, closed)
	})
	t.Run("over_limit_drops_marker", func(t *testing.T) {
		const marker = "PRIVATE_MARKER_AC152_GZIP_OVER"
		decoded := prefix + strings.Repeat("x", readLimit+1024) + " " + marker + suffix
		code, body, closed, err := runAC152OpenAIForwardError(t, ac152EncodeGzipError(t, decoded), "gzip")
		require.Error(t, err)
		require.Equal(t, http.StatusBadRequest, code)
		require.NotContains(t, body, marker)
		require.Equal(t, 1, closed)
	})
}
