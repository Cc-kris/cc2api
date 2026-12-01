package repository

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func TestDecompressResponseBodyZstd(t *testing.T) {
	var encoded bytes.Buffer
	writer, err := zstd.NewWriter(&encoded)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("decoded payload")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	resp := &http.Response{
		Header:        http.Header{"Content-Encoding": []string{"zstd"}, "Content-Length": []string{"42"}},
		Body:          io.NopCloser(bytes.NewReader(encoded.Bytes())),
		ContentLength: int64(encoded.Len()),
	}
	decompressResponseBody(resp)
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "decoded payload" {
		t.Fatalf("body = %q, want decoded payload", got)
	}
	if resp.Header.Get("Content-Encoding") != "" || resp.Header.Get("Content-Length") != "" || resp.ContentLength != -1 {
		t.Fatalf("compressed response headers were not cleared: %#v, length=%d", resp.Header, resp.ContentLength)
	}
	_ = resp.Body.Close()
}

func TestDecompressResponseBodyZstdInvalidFrameKeepsResponse(t *testing.T) {
	original := []byte("not a zstd frame")
	resp := &http.Response{
		Header:        http.Header{"Content-Encoding": []string{"zstd"}, "Content-Length": []string{"16"}},
		Body:          io.NopCloser(strings.NewReader(string(original))),
		ContentLength: int64(len(original)),
	}
	decompressResponseBody(resp)
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, original) {
		t.Fatalf("body = %q, want original bytes", got)
	}
	if resp.Header.Get("Content-Encoding") != "zstd" || resp.Header.Get("Content-Length") != "16" || resp.ContentLength != int64(len(original)) {
		t.Fatalf("invalid-frame response metadata changed: %#v, length=%d", resp.Header, resp.ContentLength)
	}
	_ = resp.Body.Close()
}

type zstdTrackedSourceBody struct {
	io.Reader
	closed bool
}

func (b *zstdTrackedSourceBody) Close() error {
	b.closed = true
	return nil
}

func TestDecompressResponseBodyZstdCloseReleasesDecoderAndSource(t *testing.T) {
	var encoded bytes.Buffer
	writer, err := zstd.NewWriter(&encoded)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("small payload")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	source := &zstdTrackedSourceBody{Reader: bytes.NewReader(encoded.Bytes())}
	resp := &http.Response{
		Header:        http.Header{"Content-Encoding": []string{"zstd"}},
		Body:          source,
		ContentLength: int64(encoded.Len()),
	}
	decompressResponseBody(resp)

	if err := resp.Body.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if !source.closed {
		t.Fatal("Close() did not close the original response body")
	}
	n, err := resp.Body.Read(make([]byte, 16))
	if n != 0 || !errors.Is(err, zstd.ErrDecoderClosed) {
		t.Fatalf("Read after Close() = (%d, %v), want (0, zstd.ErrDecoderClosed)", n, err)
	}
}
