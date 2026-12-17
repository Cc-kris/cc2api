package httputil

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/klauspost/compress/zstd"
)

const (
	requestBodyReadInitCap    = 512
	requestBodyReadMaxInitCap = 1 << 20
)

// maxDecompressedBodySize limits the decompressed request body to 64 MB
// to prevent decompression bomb attacks.
//
// It can be raised at runtime via SUB2API_MAX_NORMALIZED_BODY_SIZE (bytes)
// for deployments whose clients legitimately send very large JSON bodies
// (e.g. base64-encoded screenshots). The runtime value is resolved once at
// package init; invalid values fall back to the default.
const defaultMaxDecompressedBodySize = 64 << 20

var maxDecompressedBodySize = func() int64 {
	if raw := strings.TrimSpace(os.Getenv("SUB2API_MAX_NORMALIZED_BODY_SIZE")); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
			return n
		}
	}
	return defaultMaxDecompressedBodySize
}()

const RequestBodyTooLargeClientMessage = "上传的图片太大，请压缩上传的图片"

type RequestBodyReadErrorKind string

const (
	RequestBodyReadFailed             RequestBodyReadErrorKind = "read_failed"
	RequestBodyReadClientDisconnected RequestBodyReadErrorKind = "client_disconnected"
	RequestBodyReadIncompleteBody     RequestBodyReadErrorKind = "incomplete_body"
	RequestBodyReadTimeout            RequestBodyReadErrorKind = "read_timeout"
	RequestBodyDecodeFailed           RequestBodyReadErrorKind = "decode_failed"
	RequestBodyUnsupportedEncoding    RequestBodyReadErrorKind = "unsupported_encoding"
)

type RequestBodyReadError struct {
	Kind          RequestBodyReadErrorKind
	BytesRead     int64
	ContentLength int64
	Encoding      string
	Err           error
}

func (e *RequestBodyReadError) Error() string {
	if e == nil {
		return "request body read failed"
	}
	if e.Err == nil {
		return string(e.Kind)
	}
	return fmt.Sprintf("%s: %v", e.Kind, e.Err)
}

func (e *RequestBodyReadError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func RequestBodyReadErrorInfo(err error) (*RequestBodyReadError, bool) {
	var readErr *RequestBodyReadError
	if errors.As(err, &readErr) && readErr != nil {
		return readErr, true
	}
	return nil, false
}

// ReadRequestBodyWithPrealloc reads request body with preallocated buffer based
// on content length, transparently decoding any Content-Encoding the upstream
// client used to compress the body (zstd, gzip, deflate).
func ReadRequestBodyWithPrealloc(req *http.Request) ([]byte, error) {
	if req == nil || req.Body == nil {
		return nil, nil
	}

	capHint := requestBodyReadInitCap
	if req.ContentLength > 0 {
		switch {
		case req.ContentLength < int64(requestBodyReadInitCap):
			capHint = requestBodyReadInitCap
		case req.ContentLength > int64(requestBodyReadMaxInitCap):
			capHint = requestBodyReadMaxInitCap
		default:
			capHint = int(req.ContentLength)
		}
	}

	raw, bytesRead, err := readRequestBodyChunks(req.Body, capHint, req.ContentLength)
	if err != nil {
		return nil, &RequestBodyReadError{
			Kind:          classifyRequestBodyReadError(err),
			BytesRead:     bytesRead,
			ContentLength: req.ContentLength,
			Encoding:      strings.ToLower(strings.TrimSpace(req.Header.Get("Content-Encoding"))),
			Err:           err,
		}
	}
	enc := strings.ToLower(strings.TrimSpace(req.Header.Get("Content-Encoding")))
	if enc == "" || enc == "identity" {
		return raw, nil
	}

	decoded, err := decompressRequestBody(enc, raw)
	if err != nil {
		return nil, &RequestBodyReadError{
			Kind:          classifyRequestBodyDecodeError(enc, err),
			BytesRead:     bytesRead,
			ContentLength: req.ContentLength,
			Encoding:      enc,
			Err:           fmt.Errorf("decode Content-Encoding %q: %w", enc, err),
		}
	}

	req.Header.Del("Content-Encoding")
	req.Header.Del("Content-Length")
	req.ContentLength = int64(len(decoded))

	return decoded, nil
}

// readRequestBodyChunks reads into independently sized chunks and assembles
// them once. Content-Length is only an allocation hint; EOF and wrapped
// readers (for example, http.MaxBytesReader) still determine the body boundary.
func readRequestBodyChunks(reader io.Reader, capacity int, contentLength int64) ([]byte, int64, error) {
	const maxConsecutiveEmptyReads = 100
	var chunks [][]byte
	total, emptyReads := 0, 0
	for {
		chunkSize := capacity
		if contentLength >= int64(total) && contentLength-int64(total) < int64(chunkSize) {
			// Leave room to observe EOF or data beyond the size hint.
			chunkSize = int(contentLength-int64(total)) + 1
		}
		chunk := make([]byte, chunkSize)
		used := 0
		var err error
		for used < len(chunk) && err == nil {
			var n int
			n, err = reader.Read(chunk[used:])
			used += n
			if n > 0 {
				emptyReads = 0
			} else if err == nil {
				emptyReads++
				if emptyReads == maxConsecutiveEmptyReads {
					err = io.ErrNoProgress
				}
			}
		}
		total += used
		if err != nil && err != io.EOF {
			return nil, int64(total), err
		}
		if err == io.EOF && len(chunks) == 0 {
			return chunk[:used], int64(total), nil
		}
		if used > 0 {
			chunks = append(chunks, chunk[:used])
		}
		if err == io.EOF {
			if len(chunks) == 1 {
				return chunks[0], int64(total), nil
			}
			body := make([]byte, total)
			offset := 0
			for _, part := range chunks {
				offset += copy(body[offset:], part)
			}
			return body, int64(total), nil
		}
		capacity = min(capacity*2, requestBodyReadMaxInitCap)
	}
}

const jsonUTF8BOMLen = 3

// ReadLenientJSONRequestBodyWithPrealloc reads and decompresses a request body,
// escapes raw control bytes only while inside JSON strings, and enforces a normalized size limit.
func ReadLenientJSONRequestBodyWithPrealloc(req *http.Request, maxNormalizedBytes int64) ([]byte, error) {
	body, err := ReadRequestBodyWithPrealloc(req)
	if err != nil {
		return nil, err
	}
	return NormalizeLenientJSONRequestBody(body, maxNormalizedBytes)
}

func NormalizeLenientJSONRequestBody(body []byte, maxNormalizedBytes int64) ([]byte, error) {
	// The route limit governs the normalized size; callers that pass zero fall
	// back to the package default. The clamp to maxDecompressedBodySize used to
	// cap every JSON route at 64 MB regardless of configuration, which rejected
	// legitimate large bodies (e.g. multi-image base64 screenshots) on routes
	// configured for 512 MB. Decompression-bomb protection lives in
	// decompressRequestBody, which still enforces maxDecompressedBodySize.
	if maxNormalizedBytes <= 0 {
		maxNormalizedBytes = maxDecompressedBodySize
	}
	if len(body) >= jsonUTF8BOMLen && body[0] == 0xef && body[1] == 0xbb && body[2] == 0xbf {
		body = body[jsonUTF8BOMLen:]
	}
	if int64(len(body)) > maxNormalizedBytes {
		return nil, &http.MaxBytesError{Limit: maxNormalizedBytes}
	}
	var out []byte
	inString, escaped := false, false
	for i, b := range body {
		if inString && (b < 0x20 || b == 0x7f) {
			if out == nil {
				out = make([]byte, 0, min(len(body)+6, int(maxNormalizedBytes)))
				out = append(out, body[:i]...)
			}
			if int64(len(out)+6) > maxNormalizedBytes {
				return nil, &http.MaxBytesError{Limit: maxNormalizedBytes}
			}
			const hex = "0123456789abcdef"
			out = append(out, '\\', 'u', '0', '0', hex[b>>4], hex[b&0x0f])
			escaped = false
			continue
		}
		switch {
		case escaped:
			escaped = false
		case inString && b == '\\':
			escaped = true
		case b == '"':
			inString = !inString
		}
		if out != nil {
			if int64(len(out)+1) > maxNormalizedBytes {
				return nil, &http.MaxBytesError{Limit: maxNormalizedBytes}
			}
			out = append(out, b)
		}
	}
	if out != nil {
		return out, nil
	}
	return body, nil
}

func classifyRequestBodyReadError(err error) RequestBodyReadErrorKind {
	if err == nil {
		return RequestBodyReadFailed
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, net.ErrClosed) {
		return RequestBodyReadClientDisconnected
	}
	if errors.Is(err, context.DeadlineExceeded) || isNetTimeout(err) {
		return RequestBodyReadTimeout
	}
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return RequestBodyReadIncompleteBody
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "client disconnected"), strings.Contains(msg, "connection reset by peer"), strings.Contains(msg, "broken pipe"), strings.Contains(msg, "use of closed network connection"):
		return RequestBodyReadClientDisconnected
	case strings.Contains(msg, "timeout"), strings.Contains(msg, "deadline exceeded"):
		return RequestBodyReadTimeout
	case strings.Contains(msg, "unexpected eof"), strings.Contains(msg, "early eof"):
		return RequestBodyReadIncompleteBody
	default:
		return RequestBodyReadFailed
	}
}

func classifyRequestBodyDecodeError(encoding string, err error) RequestBodyReadErrorKind {
	if strings.EqualFold(strings.TrimSpace(encoding), "") {
		return RequestBodyDecodeFailed
	}
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "unsupported content-encoding") {
		return RequestBodyUnsupportedEncoding
	}
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "unsupported") {
		return RequestBodyUnsupportedEncoding
	}
	return RequestBodyDecodeFailed
}

func isNetTimeout(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func decompressRequestBody(encoding string, raw []byte) ([]byte, error) {
	switch encoding {
	case "zstd":
		dec, err := zstd.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		defer dec.Close()
		return io.ReadAll(io.LimitReader(dec, maxDecompressedBodySize))
	case "gzip", "x-gzip":
		gr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		defer func() { _ = gr.Close() }()
		return io.ReadAll(io.LimitReader(gr, maxDecompressedBodySize))
	case "deflate":
		zr, err := zlib.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		defer func() { _ = zr.Close() }()
		return io.ReadAll(io.LimitReader(zr, maxDecompressedBodySize))
	default:
		return nil, errors.New("unsupported Content-Encoding")
	}
}
