package httputil

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"testing"
	"testing/iotest"
)

type v13BodyReaderOnly struct{ io.Reader }

// V13-R23 (upstream 7e62731863): chunked prealloc reading preserves exact bytes
// across arbitrary declared Content-Length headers.
func TestReadRequestBodyChunksPreservesContent(t *testing.T) {
	for _, size := range []int{0, 1, 512, 513, 1 << 20, (2 << 20) + 17} {
		body := bytes.Repeat([]byte{'x'}, size)
		for _, declared := range []int64{-1, 0, 1, int64(size), 1 << 40} {
			t.Run(fmt.Sprintf("size_%d_length_%d", size, declared), func(t *testing.T) {
				req := &http.Request{
					Body:          io.NopCloser(v13BodyReaderOnly{bytes.NewReader(body)}),
					ContentLength: declared,
					Header:        make(http.Header),
				}
				got, err := ReadRequestBodyWithPrealloc(req)
				if err != nil || !bytes.Equal(got, body) {
					t.Fatalf("body was lost or changed: %v", err)
				}
			})
		}
	}
}

// V13-R23 (upstream 7e62731863): read errors mid-stream must propagate cleanly
// without returning a truncated body.
func TestReadRequestBodyChunksPreservesReadErrors(t *testing.T) {
	for _, readErr := range []error{io.ErrUnexpectedEOF, errors.New("connection reset")} {
		reader := io.MultiReader(bytes.NewReader([]byte("partial")), iotest.ErrReader(readErr))
		req := &http.Request{
			Body:          io.NopCloser(reader),
			ContentLength: 100,
			Header:        make(http.Header),
		}
		got, err := ReadRequestBodyWithPrealloc(req)
		if !errors.Is(err, readErr) || got != nil {
			t.Fatalf("truncated body accepted: body=%q err=%v", got, err)
		}
	}
}

// V13-R23 (upstream 7e62731863): http.MaxBytesReader limits must remain intact
// and surface *http.MaxBytesError with the original limit.
func TestReadRequestBodyChunksPreservesMaxBytesReader(t *testing.T) {
	body := bytes.Repeat([]byte{'x'}, (2<<20)+1)
	req := &http.Request{
		Body:          http.MaxBytesReader(nil, io.NopCloser(bytes.NewReader(body)), 2<<20),
		ContentLength: int64(len(body)),
		Header:        make(http.Header),
	}
	got, err := ReadRequestBodyWithPrealloc(req)
	var limitErr *http.MaxBytesError
	if !errors.As(err, &limitErr) || limitErr.Limit != 2<<20 || got != nil {
		t.Fatalf("body limit changed: len=%d err=%v", len(got), err)
	}
}
