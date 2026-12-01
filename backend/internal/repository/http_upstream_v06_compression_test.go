package repository

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/require"
)

type v06CompressedTestBody struct {
	*bytes.Reader
	closed int
}

func (b *v06CompressedTestBody) Close() error {
	b.closed++
	return nil
}

func TestV06HTTPUpstreamDecodesCompressedReplies(t *testing.T) {
	for _, tc := range []struct {
		encoding string
		status   int
		media    string
		payload  string
	}{
		{"gzip", http.StatusOK, "text/event-stream", "data: {\"type\":\"response.completed\"}\n\n"},
		{"zstd", http.StatusBadGateway, "application/json", `{"error":{"message":"test upstream unavailable"}}`},
	} {
		t.Run(tc.encoding, func(t *testing.T) {
			var encoded bytes.Buffer
			var encoder io.WriteCloser
			if tc.encoding == "gzip" {
				encoder = gzip.NewWriter(&encoded)
			} else {
				var err error
				encoder, err = zstd.NewWriter(&encoded)
				require.NoError(t, err)
			}
			_, err := io.WriteString(encoder, tc.payload)
			require.NoError(t, err)
			require.NoError(t, encoder.Close())
			source := &v06CompressedTestBody{Reader: bytes.NewReader(encoded.Bytes())}
			const accountID = 123
			calls := 0
			upstream := installGrokIdentityTestClient(t, accountID, func(req *http.Request) (*http.Response, error) {
				calls++
				require.Equal(t, tc.encoding, req.Header.Get("Accept-Encoding"))
				require.Equal(t, "fixture.invalid", req.URL.Host)
				return &http.Response{
					StatusCode: tc.status,
					Header: http.Header{
						"Content-Encoding": {tc.encoding},
						"Content-Length":   {strconv.Itoa(encoded.Len())},
						"Content-Type":     {tc.media},
					},
					ContentLength: int64(encoded.Len()),
					Body:          source,
				}, nil
			})
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://fixture.invalid/v1/responses", nil)
			require.NoError(t, err)
			req.Header.Set("Accept-Encoding", tc.encoding)
			resp, err := upstream.Do(req, "", accountID, 1)
			require.NoError(t, err)
			t.Cleanup(func() {
				if source.closed == 0 {
					_ = resp.Body.Close()
				}
			})
			require.Equal(t, 1, calls)
			require.Equal(t, tc.status, resp.StatusCode)
			require.Equal(t, tc.media, resp.Header.Get("Content-Type"))
			require.Empty(t, resp.Header.Get("Content-Encoding"))
			require.Empty(t, resp.Header.Get("Content-Length"))
			require.EqualValues(t, -1, resp.ContentLength)
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.Equal(t, tc.payload, string(body))
			require.NoError(t, resp.Body.Close())
			require.Equal(t, 1, source.closed)
			require.Len(t, upstream.clients, 1)
			for _, entry := range upstream.clients {
				require.Zero(t, atomic.LoadInt64(&entry.inFlight))
			}
		})
	}
}
