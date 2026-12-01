package repository

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"strconv"
	"testing"
)

// A gzip Content-Encoding whose body is not a gzip stream must leave the
// response body and headers untouched, as the decompressResponseBody comment
// promises. gzip.NewReader buffers header reads from the source, so the failed
// attempt must not consume bytes that the caller still needs to read.
func TestDecompressResponseBodyGzipInvalidHeaderKeepsResponse(t *testing.T) {
	// The original response spans both the captured prefix and unread data.
	original := bytes.Repeat([]byte("plain upstream error\n"), 512)
	length := strconv.Itoa(len(original))
	resp := &http.Response{
		Header:        http.Header{"Content-Encoding": []string{"gzip"}, "Content-Length": []string{length}},
		Body:          io.NopCloser(bytes.NewReader(original)),
		ContentLength: int64(len(original)),
	}
	decompressResponseBody(resp)
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, original) {
		t.Fatalf("body did not preserve original bytes: got %d bytes, want %d", len(got), len(original))
	}
	if resp.Header.Get("Content-Encoding") != "gzip" || resp.Header.Get("Content-Length") != length || resp.ContentLength != int64(len(original)) {
		t.Fatalf("invalid-gzip response metadata changed: %#v, length=%d", resp.Header, resp.ContentLength)
	}
	_ = resp.Body.Close()
}

func TestDecompressResponseBodyGzipValidStreamStillDecodes(t *testing.T) {
	var encoded bytes.Buffer
	zw := gzip.NewWriter(&encoded)
	if _, err := zw.Write([]byte("decoded gzip payload")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	resp := &http.Response{
		Header:        http.Header{"Content-Encoding": []string{"gzip"}, "Content-Length": []string{strconv.Itoa(encoded.Len())}},
		Body:          io.NopCloser(bytes.NewReader(encoded.Bytes())),
		ContentLength: int64(encoded.Len()),
	}
	decompressResponseBody(resp)
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "decoded gzip payload" {
		t.Fatalf("body = %q, want decoded gzip payload", got)
	}
	if resp.Header.Get("Content-Encoding") != "" || resp.Header.Get("Content-Length") != "" || resp.ContentLength != -1 {
		t.Fatalf("gzip response headers were not cleared: %#v, length=%d", resp.Header, resp.ContentLength)
	}
	_ = resp.Body.Close()
}
