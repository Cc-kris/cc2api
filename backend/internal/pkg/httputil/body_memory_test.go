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

// Match an HTTP body that provides Read, not bytes.Reader's WriterTo fast path.
type fixtureBodyReader struct{ io.Reader }

func TestReadRequestBodyChunksPreservesBytes(t *testing.T) {
	pattern := []byte("  {\"image\":\"AaBbCcDd==\"}\r\n\t")
	for _, size := range []int{0, 1, 512, 513, 1 << 20, (2 << 20) + 17} {
		body := bytes.Repeat(pattern, (size+len(pattern)-1)/len(pattern))[:size]
		for _, declared := range []int64{-1, 0, 1, int64(size)} {
			t.Run(fmt.Sprintf("size_%d_length_%d", size, declared), func(t *testing.T) {
				req := &http.Request{Body: io.NopCloser(fixtureBodyReader{bytes.NewReader(body)}), ContentLength: declared}
				got, err := ReadRequestBodyWithPrealloc(req)
				if err != nil || !bytes.Equal(got, body) {
					t.Fatalf("body changed: got %d bytes, want %d; err=%v", len(got), len(body), err)
				}
			})
		}
	}
}

func TestReadRequestBodyChunksKeepsFinalBytesAtEOF(t *testing.T) {
	fixture := bytes.Repeat([]byte{'a', 'b', 'c', 'd'}, 321)
	reader := iotest.DataErrReader(iotest.HalfReader(bytes.NewReader(fixture)))
	body, err := ReadRequestBodyWithPrealloc(&http.Request{Body: io.NopCloser(reader), ContentLength: -1})
	if err != nil || !bytes.Equal(body, fixture) {
		t.Fatalf("final data was lost: got %d bytes, want %d; err=%v", len(body), len(fixture), err)
	}
}

type noProgressBodyReader struct{}

func (noProgressBodyReader) Read([]byte) (int, error) { return 0, nil }

func TestReadRequestBodyChunksStopsAfterEmptyReads(t *testing.T) {
	body, err := ReadRequestBodyWithPrealloc(&http.Request{Body: io.NopCloser(noProgressBodyReader{}), ContentLength: -1})
	if body != nil || !errors.Is(err, io.ErrNoProgress) {
		t.Fatalf("expected no progress error, got bytes=%d err=%v", len(body), err)
	}
}

func TestReadRequestBodyChunksPreservesErrorsAndLimits(t *testing.T) {
	t.Run("read error after partial bytes", func(t *testing.T) {
		partial := bytes.Repeat([]byte{'a'}, 1537)
		reader := io.MultiReader(bytes.NewReader(partial), iotest.ErrReader(io.ErrUnexpectedEOF))
		req := &http.Request{Body: io.NopCloser(reader), ContentLength: 2048}
		body, err := ReadRequestBodyWithPrealloc(req)
		info, ok := RequestBodyReadErrorInfo(err)
		if body != nil || !errors.Is(err, io.ErrUnexpectedEOF) || !ok || info.Kind != RequestBodyReadIncompleteBody || info.BytesRead != int64(len(partial)) || info.ContentLength != req.ContentLength {
			t.Fatalf("partial read was not preserved: bytes=%d err=%#v", len(body), err)
		}
	})

	t.Run("in-memory reader limit", func(t *testing.T) {
		const limit = 1024
		fixture := bytes.Repeat([]byte{'a'}, limit+1)
		req := &http.Request{Body: http.MaxBytesReader(nil, io.NopCloser(bytes.NewReader(fixture)), limit), ContentLength: -1}
		body, err := ReadRequestBodyWithPrealloc(req)
		var maxErr *http.MaxBytesError
		info, ok := RequestBodyReadErrorInfo(err)
		if body != nil || !errors.As(err, &maxErr) || maxErr.Limit != limit || !ok || info.BytesRead != limit {
			t.Fatalf("local reader limit changed: bytes=%d err=%#v", len(body), err)
		}
	})
}

// Heap-only fixtures: these benchmarks never start a listener or send a request.
func BenchmarkReadLargeBody(b *testing.B) {
	for _, size := range []int{512 << 10, 69 << 20} {
		fixture := bytes.Repeat([]byte{'a', 'b', 'c', 'd'}, size/4)
		for _, known := range []bool{true, false} {
			b.Run(fmt.Sprintf("bytes_%d/known_length_%t", size, known), func(b *testing.B) {
				length := int64(-1)
				if known {
					length = int64(size)
				}
				b.ReportAllocs()
				b.SetBytes(int64(size))
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					req := &http.Request{Body: io.NopCloser(fixtureBodyReader{bytes.NewReader(fixture)}), ContentLength: length}
					body, err := ReadRequestBodyWithPrealloc(req)
					if err != nil || !bytes.Equal(body, fixture) {
						b.Fatalf("body changed: got %d bytes, want %d; err=%v", len(body), len(fixture), err)
					}
				}
			})
		}
	}
}
