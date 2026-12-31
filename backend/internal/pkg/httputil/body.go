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
	"time"

	"github.com/klauspost/compress/zstd"
)

// DefaultRequestBodyReadIdleTimeout bounds how long a request body read may wait
// without receiving any bytes before failing with a read timeout (408).
const DefaultRequestBodyReadIdleTimeout = 30 * time.Second

// ErrRequestBodyReadIdleTimeout is returned when no bytes arrive from the client
// body within the idle timeout window.
var ErrRequestBodyReadIdleTimeout error = &requestBodyReadIdleTimeoutError{}

type requestBodyReadIdleTimeoutError struct{}

func (*requestBodyReadIdleTimeoutError) Error() string   { return "request body read idle timeout" }
func (*requestBodyReadIdleTimeoutError) Timeout() bool   { return true }
func (*requestBodyReadIdleTimeoutError) Temporary() bool { return true }
func (*requestBodyReadIdleTimeoutError) Unwrap() error   { return os.ErrDeadlineExceeded }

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
	Elapsed       time.Duration
	Err           error
}

func (e *RequestBodyReadError) Error() string {
	if e == nil {
		return "request body read failed"
	}
	if e.Err == nil {
		return string(e.Kind)
	}
	if e.Kind == "" {
		return e.Err.Error()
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
	return ReadRequestBodyWithIdleTimeout(req, 0)
}

// ReadRequestBodyWithIdleTimeout reads a bounded request body like
// ReadRequestBodyWithPrealloc while enforcing a refreshable per-read idle timeout
// whenever idleTimeout > 0. Receiving any bytes refreshes the timer; stalling past
// idleTimeout aborts the body read and returns an error classified as
// RequestBodyReadTimeout (408).
func ReadRequestBodyWithIdleTimeout(req *http.Request, idleTimeout time.Duration) ([]byte, error) {
	return ReadRequestBodyWithIdleTimeoutAndWriter(req, nil, idleTimeout)
}

// ReadRequestBodyWithIdleTimeoutAndWriter works like ReadRequestBodyWithIdleTimeout
// and also refreshes the underlying HTTP connection read deadline via
// http.ResponseController whenever w supports SetReadDeadline.
func ReadRequestBodyWithIdleTimeoutAndWriter(req *http.Request, w http.ResponseWriter, idleTimeout time.Duration) ([]byte, error) {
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

	startedAt := time.Now()
	var (
		raw       []byte
		bytesRead int64
		err       error
	)
	if idleTimeout > 0 {
		raw, bytesRead, err = readRequestBodyChunksWithIdleTimeout(req.Context(), req.Body, w, capHint, idleTimeout)
	} else {
		raw, bytesRead, err = readRequestBodyChunks(req.Context(), req.Body, capHint, req.ContentLength)
	}
	if err != nil {
		return nil, &RequestBodyReadError{
			Kind:          classifyLocalRequestBodyReadErrorKind(err),
			BytesRead:     bytesRead,
			ContentLength: req.ContentLength,
			Encoding:      strings.ToLower(strings.TrimSpace(req.Header.Get("Content-Encoding"))),
			Elapsed:       time.Since(startedAt),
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
			Elapsed:       time.Since(startedAt),
			Err:           fmt.Errorf("decode Content-Encoding %q: %w", enc, err),
		}
	}

	req.Header.Del("Content-Encoding")
	req.Header.Del("Content-Length")
	req.ContentLength = int64(len(decoded))

	return decoded, nil
}

type idleBodyReadChunk struct {
	data []byte
	err  error
}

func isRequestBodyReadTimeoutError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrRequestBodyReadIdleTimeout) || errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func readRequestBodyChunksWithIdleTimeout(ctx context.Context, body io.ReadCloser, w http.ResponseWriter, capHint int, idleTimeout time.Duration) (out []byte, total int64, retErr error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
	}
	if w != nil {
		rc := http.NewResponseController(w)
		if err := rc.SetReadDeadline(time.Now().Add(idleTimeout)); err == nil {
			return readRequestBodyChunksWithSocketIdleDeadline(body, rc, capHint, idleTimeout)
		}
	}
	return readRequestBodyChunksWithTimerIdleTimeout(ctx, body, capHint, idleTimeout)
}

// readRequestBodyChunksWithSocketIdleDeadline enforces a refreshable per-read
// idle timeout synchronously using the underlying HTTP connection read deadline.
// Avoiding a background reader goroutine prevents goroutine leaks and eliminates
// select races between deadline expiry and request context cancellation.
func readRequestBodyChunksWithSocketIdleDeadline(body io.ReadCloser, rc *http.ResponseController, capHint int, idleTimeout time.Duration) (out []byte, total int64, retErr error) {
	const (
		chunkReadSize            = 32 * 1024
		maxConsecutiveEmptyReads = 100
	)
	defer func() {
		// Clear the socket read deadline on normal completion so keep-alive
		// connections remain clean for subsequent requests.
		if retErr == nil {
			_ = rc.SetReadDeadline(time.Time{})
		}
	}()

	out = make([]byte, 0, capHint)
	buf := make([]byte, chunkReadSize)
	emptyReads := 0
	for {
		_ = rc.SetReadDeadline(time.Now().Add(idleTimeout))
		n, err := body.Read(buf)
		if n > 0 {
			emptyReads = 0
			out = append(out, buf[:n]...)
			total += int64(n)
		} else if err == nil {
			emptyReads++
			if emptyReads >= maxConsecutiveEmptyReads {
				return nil, total, io.ErrNoProgress
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return out, total, nil
			}
			if isRequestBodyReadTimeoutError(err) {
				return nil, total, ErrRequestBodyReadIdleTimeout
			}
			return nil, total, err
		}
	}
}

func readRequestBodyChunksWithTimerIdleTimeout(ctx context.Context, body io.ReadCloser, capHint int, idleTimeout time.Duration) (out []byte, total int64, retErr error) {
	const (
		chunkReadSize            = 32 * 1024
		maxConsecutiveEmptyReads = 100
	)
	ch := make(chan idleBodyReadChunk, 1)
	done := make(chan struct{})

	go func() {
		defer close(ch)
		emptyReads := 0
		for {
			buf := make([]byte, chunkReadSize)
			n, err := body.Read(buf)
			if n > 0 {
				emptyReads = 0
			} else if err == nil {
				emptyReads++
				if emptyReads >= maxConsecutiveEmptyReads {
					err = io.ErrNoProgress
				}
			}
			if n > 0 || err != nil {
				var payload []byte
				if n > 0 {
					payload = buf[:n]
				}
				select {
				case ch <- idleBodyReadChunk{data: payload, err: err}:
				case <-done:
					return
				}
			}
			if err != nil {
				return
			}
			select {
			case <-done:
				return
			default:
			}
		}
	}()

	idleDeadline := time.Now().Add(idleTimeout)
	timer := time.NewTimer(idleTimeout)
	defer func() {
		close(done)
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
	}()

	abortRead := func() {
		go func() { _ = body.Close() }()
	}

	out = make([]byte, 0, capHint)
	var ctxDone <-chan struct{}
	if ctx != nil {
		ctxDone = ctx.Done()
	}

	for {
		select {
		case <-timer.C:
			abortRead()
			return nil, total, ErrRequestBodyReadIdleTimeout
		case <-ctxDone:
			abortRead()
			select {
			case <-timer.C:
				return nil, total, ErrRequestBodyReadIdleTimeout
			default:
			}
			if !time.Now().Before(idleDeadline) {
				return nil, total, ErrRequestBodyReadIdleTimeout
			}
			return nil, total, ctx.Err()
		case chunk, ok := <-ch:
			if !ok {
				return out, total, nil
			}
			if len(chunk.data) > 0 {
				out = append(out, chunk.data...)
				total += int64(len(chunk.data))
				idleDeadline = time.Now().Add(idleTimeout)
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(idleTimeout)
			}
			if chunk.err != nil {
				if errors.Is(chunk.err, io.EOF) {
					return out, total, nil
				}
				if isRequestBodyReadTimeoutError(chunk.err) {
					return nil, total, ErrRequestBodyReadIdleTimeout
				}
				return nil, total, chunk.err
			}
		}
	}
}

// readRequestBodyChunks reads into independently sized chunks and assembles
// them once. Content-Length is only an allocation hint; EOF and wrapped
// readers (for example, http.MaxBytesReader) still determine the body boundary.
func readRequestBodyChunks(ctx context.Context, reader io.Reader, capacity int, contentLength int64) ([]byte, int64, error) {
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
			if ctx != nil {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return nil, int64(total + used), ctxErr
				}
			}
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
		// Report the read error before the context: on HTTP/1 a read deadline
		// also cancels the request context, which would hide the timeout.
		if err != nil && err != io.EOF {
			return nil, int64(total), err
		}
		if ctx != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, int64(total), ctxErr
			}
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

func classifyLocalRequestBodyReadErrorKind(err error) RequestBodyReadErrorKind {
	if err == nil {
		return RequestBodyReadFailed
	}
	if isRequestBodyReadTimeoutError(err) {
		return RequestBodyReadTimeout
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, net.ErrClosed) {
		return RequestBodyReadClientDisconnected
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
