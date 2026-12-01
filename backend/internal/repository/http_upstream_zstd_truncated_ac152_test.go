//go:build unit

package repository

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/require"
)

// ac152ZstdTruncatedObservation records what HTTPUpstream.Do hands back for a
// zstd-labelled body.
type ac152ZstdTruncatedObservation struct {
	encodingAfterDo string
	contentLenAfter string
	contentLength   int64
	bodyBytes       []byte
	readErr         error
}

func ac152DoZstdTruncated(t *testing.T, wire []byte) ac152ZstdTruncatedObservation {
	t.Helper()
	const accountID = 1521
	source := &v06CompressedTestBody{Reader: bytes.NewReader(wire)}
	upstream := installGrokIdentityTestClient(t, accountID, func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header: http.Header{
				"Content-Encoding": {"zstd"},
				"Content-Length":   {strconv.Itoa(len(wire))},
				"Content-Type":     {"application/json"},
			},
			ContentLength: int64(len(wire)),
			Body:          source,
		}, nil
	})
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://fixture.invalid/v1/responses", nil)
	require.NoError(t, err)
	req.Header.Set("Accept-Encoding", "zstd")
	resp, err := upstream.Do(req, "", accountID, 1)
	require.NoError(t, err)
	obs := ac152ZstdTruncatedObservation{
		encodingAfterDo: resp.Header.Get("Content-Encoding"),
		contentLenAfter: resp.Header.Get("Content-Length"),
		contentLength:   resp.ContentLength,
	}
	obs.bodyBytes, obs.readErr = io.ReadAll(resp.Body)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, 1, source.closed)
	return obs
}

func ac152EncodeZstdFixture(t *testing.T, plain string) []byte {
	t.Helper()
	var encoded bytes.Buffer
	enc, err := zstd.NewWriter(&encoded)
	require.NoError(t, err)
	_, err = io.WriteString(enc, plain)
	require.NoError(t, err)
	require.NoError(t, enc.Close())
	return encoded.Bytes()
}

// TestAC152ZstdTruncatedFrameHeaderFallback validates that HTTPUpstream.Do
// preserves the raw body and headers when the zstd frame header is truncated
// or invalid. This is the preflight validation fallback: the frame header
// cannot be safely decoded, so the compressed body is not stripped.
func TestAC152ZstdTruncatedFrameHeaderFallback(t *testing.T) {
	plain := `{"error":{"message":"synthetic fixture body for truncation probe"}}`
	full := ac152EncodeZstdFixture(t, plain)
	var header zstd.Header
	require.NoError(t, header.Decode(full))
	require.Greater(t, header.HeaderSize, 5)

	for name, wire := range map[string][]byte{
		"magic_only":       full[:4],
		"frame_header_cut": full[:header.HeaderSize-1],
	} {
		t.Run(name, func(t *testing.T) {
			obs := ac152DoZstdTruncated(t, wire)
			require.Equal(t, "zstd", obs.encodingAfterDo)
			require.Equal(t, strconv.Itoa(len(wire)), obs.contentLenAfter)
			require.EqualValues(t, len(wire), obs.contentLength)
			require.Equal(t, wire, obs.bodyBytes)
			require.NoError(t, obs.readErr)
		})
	}
}

// TestAC152ZstdValidHeaderTruncatedBodyReadError validates that when the
// zstd frame header is valid but the frame body is truncated, HTTPUpstream.Do
// strips headers (since preflight passed) and errors appear during read.
func TestAC152ZstdValidHeaderTruncatedBodyReadError(t *testing.T) {
	plain := `{"error":{"message":"synthetic fixture body for truncation probe"}}`
	full := ac152EncodeZstdFixture(t, plain)

	for name, wire := range map[string][]byte{
		"mid_block_cut":     full[:len(full)/2],
		"last_byte_missing": full[:len(full)-1],
	} {
		t.Run(name, func(t *testing.T) {
			obs := ac152DoZstdTruncated(t, wire)
			// Header validation succeeded but body is truncated; headers stripped
			require.Empty(t, obs.encodingAfterDo, "Content-Encoding must be stripped after valid header preflight")
			require.Empty(t, obs.contentLenAfter, "Content-Length must be stripped after valid header preflight")
			require.EqualValues(t, -1, obs.contentLength)
			// No decoded bytes for single-block truncation
			require.Empty(t, obs.bodyBytes, "no decoded bytes expected for single-block truncation")
			require.ErrorIs(t, obs.readErr, io.ErrUnexpectedEOF, "truncated frame body must error during read")
		})
	}
}

// TestAC152ZstdValidHeaderMultiBlockTruncation validates that when the frame
// header is valid but truncation occurs mid-stream in a multi-block frame,
// previously decoded blocks are still readable before the error.
func TestAC152ZstdValidHeaderMultiBlockTruncation(t *testing.T) {
	// Plaintext larger than the 128 KiB default zstd block so a cut in the
	// last block leaves decoded earlier blocks already readable.
	big := strings.Repeat(`{"k":"synthetic-fixture-line-0123456789"}`+"\n", 8192)
	bigFull := ac152EncodeZstdFixture(t, big)
	obs := ac152DoZstdTruncated(t, bigFull[:len(bigFull)*3/4])

	// Header validation succeeded; headers stripped
	require.Empty(t, obs.encodingAfterDo, "Content-Encoding must be stripped")
	require.Empty(t, obs.contentLenAfter, "Content-Length must be stripped")
	// Earlier blocks decoded before truncation
	require.NotEmpty(t, obs.bodyBytes, "decoded prefix expected before midstream failure")
	require.True(t, strings.HasPrefix(big, string(obs.bodyBytes)), "exposed bytes must be a decoded prefix")
	require.ErrorIs(t, obs.readErr, io.ErrUnexpectedEOF, "truncated frame body must error during read")
}

// TestAC152ZstdUndecodableBodyPassthrough covers a zstd-labelled body that has
// no decodable frame header at all: an empty body and a plain body. Preflight
// fails, so headers and original bytes must reach the caller unchanged.
func TestAC152ZstdUndecodableBodyPassthrough(t *testing.T) {
	for name, wire := range map[string][]byte{
		"empty_body": {},
		"plain_body": []byte(`{"error":{"message":"synthetic plain body"}}`),
	} {
		t.Run(name, func(t *testing.T) {
			obs := ac152DoZstdTruncated(t, wire)
			require.Equal(t, "zstd", obs.encodingAfterDo)
			require.Equal(t, strconv.Itoa(len(wire)), obs.contentLenAfter)
			require.EqualValues(t, len(wire), obs.contentLength)
			require.Equal(t, wire, obs.bodyBytes)
			require.NoError(t, obs.readErr)
		})
	}
}

// ac152FailAfterReader yields prefix bytes, then returns err instead of EOF.
type ac152FailAfterReader struct {
	prefix []byte
	err    error
}

func (r *ac152FailAfterReader) Read(p []byte) (int, error) {
	if len(r.prefix) == 0 {
		return 0, r.err
	}
	n := copy(p, r.prefix)
	r.prefix = r.prefix[n:]
	return n, nil
}

// TestAC152ZstdUndecodablePlainStreamError covers a zstd-labelled plain body
// whose stream fails midway. Preflight fails before any read, so the caller
// must get the original headers and the raw bytes followed by the stream error.
func TestAC152ZstdUndecodablePlainStreamError(t *testing.T) {
	const accountID = 1523
	prefix := []byte(`{"error":{"message":"synthetic plain stream`)
	streamErr := errors.New("synthetic stream failure")
	source := &ac152FailAfterReader{prefix: prefix, err: streamErr}
	closed := 0
	upstream := installGrokIdentityTestClient(t, accountID, func(_ *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header: http.Header{
				"Content-Encoding": {"zstd"},
				"Content-Type":     {"application/json"},
			},
			ContentLength: -1,
			Body: struct {
				io.Reader
				io.Closer
			}{source, closeFunc(func() error { closed++; return nil })},
		}, nil
	})
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://fixture.invalid/v1/responses", nil)
	require.NoError(t, err)
	req.Header.Set("Accept-Encoding", "zstd")
	resp, err := upstream.Do(req, "", accountID, 1)
	require.NoError(t, err)
	require.Equal(t, "zstd", resp.Header.Get("Content-Encoding"))
	got, readErr := io.ReadAll(resp.Body)
	require.Equal(t, prefix, got)
	require.ErrorIs(t, readErr, streamErr)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, 1, closed)
}

type closeFunc func() error

func (f closeFunc) Close() error { return f() }
