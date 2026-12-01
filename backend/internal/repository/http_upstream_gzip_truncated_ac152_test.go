//go:build unit

package repository

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestAC152GzipUndecodableBodyPassthrough covers a gzip-labelled body with no
// usable gzip header: an empty body, a plain body, and a body cut inside the
// 10-byte header. gzip.NewReader fails, so headers and raw bytes must pass
// through unchanged with no read error.
func TestAC152GzipUndecodableBodyPassthrough(t *testing.T) {
	full := ac152EncodeGzipError(t, "synthetic-gzip-passthrough-body\n")
	for name, wire := range map[string][]byte{
		"empty_body":        {},
		"plain_body":        []byte(`{"error":{"message":"synthetic plain body"}}`),
		"header_first_byte": full[:1],
	} {
		t.Run(name, func(t *testing.T) {
			const accountID = 1524
			source := &v06CompressedTestBody{Reader: bytes.NewReader(wire)}
			upstream := installGrokIdentityTestClient(t, accountID, func(_ *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header: http.Header{
						"Content-Encoding": {"gzip"},
						"Content-Length":   {strconv.Itoa(len(wire))},
						"Content-Type":     {"application/json"},
					},
					ContentLength: int64(len(wire)),
					Body:          source,
				}, nil
			})
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://fixture.invalid/v1/responses", nil)
			require.NoError(t, err)
			req.Header.Set("Accept-Encoding", "gzip")
			resp, err := upstream.Do(req, "", accountID, 1)
			require.NoError(t, err)
			require.Equal(t, "gzip", resp.Header.Get("Content-Encoding"))
			require.Equal(t, strconv.Itoa(len(wire)), resp.Header.Get("Content-Length"))
			require.EqualValues(t, len(wire), resp.ContentLength)
			got, readErr := io.ReadAll(resp.Body)
			require.NoError(t, readErr)
			require.Equal(t, wire, got)
			require.NoError(t, resp.Body.Close())
			require.Equal(t, 1, source.closed)
		})
	}
}

// Exercise lazy decompression through HTTPUpstream.Do, not gzip.Reader alone.
// Once a valid header is accepted, a body/trailer error must remain visible:
// falling back to raw compressed bytes would mix two representations.
func TestAC152GzipValidHeaderBodyReadErrors(t *testing.T) {
	plain := strings.Repeat("synthetic-gzip-body-0123456789\n", 2048)
	full := ac152EncodeGzipError(t, plain)
	require.Greater(t, len(full), 20)
	corruptChecksum := bytes.Clone(full)
	corruptChecksum[len(corruptChecksum)-8] ^= 0xff

	for _, tc := range []struct {
		name     string
		wire     []byte
		wantErr  error
		wantFull bool
	}{
		{"header_only", full[:10], io.ErrUnexpectedEOF, false},
		{"body_cut", full[:len(full)/2], io.ErrUnexpectedEOF, false},
		{"trailer_cut", full[:len(full)-1], io.ErrUnexpectedEOF, true},
		{"checksum_corrupt", corruptChecksum, gzip.ErrChecksum, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const accountID = 1522
			source := &v06CompressedTestBody{Reader: bytes.NewReader(tc.wire)}
			upstream := installGrokIdentityTestClient(t, accountID, func(_ *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header: http.Header{
						"Content-Encoding": {"gzip"},
						"Content-Length":   {strconv.Itoa(len(tc.wire))},
						"Content-Type":     {"application/octet-stream"},
					},
					ContentLength: int64(len(tc.wire)),
					Body:          source,
				}, nil
			})
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://fixture.invalid/v1/responses", nil)
			require.NoError(t, err)
			req.Header.Set("Accept-Encoding", "gzip")
			resp, err := upstream.Do(req, "", accountID, 1)
			require.NoError(t, err)
			t.Cleanup(func() {
				require.NoError(t, resp.Body.Close())
				require.Equal(t, 1, source.closed)
			})
			require.Empty(t, resp.Header.Get("Content-Encoding"))
			require.Empty(t, resp.Header.Get("Content-Length"))
			require.EqualValues(t, -1, resp.ContentLength)
			decoded, readErr := io.ReadAll(resp.Body)
			require.ErrorIs(t, readErr, tc.wantErr)
			require.True(t, strings.HasPrefix(plain, string(decoded)), "must expose only a decoded prefix, never raw compressed bytes")
			if tc.wantFull {
				require.Equal(t, plain, string(decoded), "trailer failure must not discard already decoded bytes")
			}
			if tc.name == "header_only" {
				require.Empty(t, decoded)
			}
		})
	}
}
