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
	maxRequestZstdWindowSize  = 8 << 20
)

// PrereadBody 回填已读取完成的请求体：作为 io.ReadCloser 可被再次顺序消费
// （供未感知预读的调用方，如 multipart 解析），同时通过 Bytes() 让下游
// ReadRequestBodyWithPrealloc 零拷贝复原，不再重复读取或二次扣减内存预算。
//
// 约定：PrereadBody 仅用于把已读出的完整请求体从路由前置中间件交接给下游
// handler，不支持"先部分 Read 再调 Bytes()"的混用模式；Bytes() 始终返回
// 完整切片。
type PrereadBody struct {
	data   []byte
	reader *bytes.Reader
}

// NewPrereadBody 构造携带完整已读字节的请求体包装。
func NewPrereadBody(data []byte) *PrereadBody {
	return &PrereadBody{
		data:   data,
		reader: bytes.NewReader(data),
	}
}

func (p *PrereadBody) Read(b []byte) (int, error) {
	return p.reader.Read(b)
}

func (p *PrereadBody) Close() error {
	return nil
}

// Bytes 返回完整预读字节切片（零拷贝，只读语义，调用方不得就地修改）。
func (p *PrereadBody) Bytes() []byte {
	return p.data
}

// requestBodyBuffer carries only allocations owned by the current helper.
// Borrowed input (notably PrereadBody) has no charge to release: its original
// owner may still retain it even if normalization creates a replacement.
type requestBodyBuffer struct {
	data    []byte
	charged int64
}

func (b *requestBodyBuffer) release(ctx context.Context) {
	charged := b.charged
	*b = requestBodyBuffer{}
	releaseRequestBodyMemory(ctx, charged)
}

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
//
// Already-preread bodies wrapped in *PrereadBody are returned zero-copy without
// charging BodyMemoryBudget a second time.
func ReadRequestBodyWithPrealloc(req *http.Request) ([]byte, error) {
	body, err := readRequestBodyWithBudget(req)
	return body.data, err
}

func readRequestBodyWithBudget(req *http.Request) (requestBodyBuffer, error) {
	return readRequestBodyWithBudgetAndIdleTimeout(req, nil, 0)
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
	body, err := readRequestBodyWithBudgetAndIdleTimeout(req, w, idleTimeout)
	return body.data, err
}

func readRequestBodyWithBudgetAndIdleTimeout(req *http.Request, w http.ResponseWriter, idleTimeout time.Duration) (requestBodyBuffer, error) {
	if req == nil || req.Body == nil {
		return requestBodyBuffer{}, nil
	}
	if err := req.Context().Err(); err != nil {
		return requestBodyBuffer{}, &RequestBodyReadError{
			Kind:          classifyLocalRequestBodyReadErrorKind(err),
			BytesRead:     0,
			ContentLength: req.ContentLength,
			Encoding:      strings.ToLower(strings.TrimSpace(req.Header.Get("Content-Encoding"))),
			Err:           err,
		}
	}
	if preread, ok := req.Body.(*PrereadBody); ok {
		return requestBodyBuffer{data: preread.Bytes()}, nil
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
		raw       requestBodyBuffer
		bytesRead int64
		err       error
	)
	if idleTimeout > 0 {
		raw, bytesRead, err = readRequestBodyChunksWithIdleTimeoutAndBudget(req.Context(), req.Body, w, capHint, req.ContentLength, idleTimeout)
	} else {
		raw, bytesRead, err = readRequestBodyChunksWithBudget(req.Context(), req.Body, capHint, req.ContentLength)
	}
	if err != nil {
		return requestBodyBuffer{}, &RequestBodyReadError{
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

	defer raw.release(req.Context())
	decoded, err := decompressRequestBodyWithBudget(req.Context(), enc, raw.data)
	if err != nil {
		return requestBodyBuffer{}, &RequestBodyReadError{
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
	req.ContentLength = int64(len(decoded.data))

	return decoded, nil
}

type idleBodyReadChunk struct {
	data     []byte
	detached *detachedBodyMemoryReservation
	err      error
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

func readRequestBodyChunksWithIdleTimeoutAndBudget(ctx context.Context, body io.ReadCloser, w http.ResponseWriter, capHint int, contentLength int64, idleTimeout time.Duration) (requestBodyBuffer, int64, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return requestBodyBuffer{}, 0, err
		}
	}
	if w != nil {
		rc := http.NewResponseController(w)
		if err := rc.SetReadDeadline(time.Now().Add(idleTimeout)); err == nil {
			return readRequestBodyChunksWithSocketIdleDeadline(ctx, body, rc, capHint, contentLength, idleTimeout)
		}
	}
	return readRequestBodyChunksWithTimerIdleTimeout(ctx, body, capHint, contentLength, idleTimeout)
}

// readRequestBodyChunksWithSocketIdleDeadline enforces a refreshable per-read
// idle timeout synchronously using the underlying HTTP connection read deadline.
// Avoiding a background reader goroutine prevents goroutine leaks and eliminates
// select races between deadline expiry and request context cancellation.
func readRequestBodyChunksWithSocketIdleDeadline(ctx context.Context, body io.ReadCloser, rc *http.ResponseController, capHint int, contentLength int64, idleTimeout time.Duration) (result requestBodyBuffer, total int64, retErr error) {
	const (
		chunkReadSize            = 32 * 1024
		maxConsecutiveEmptyReads = 100
	)
	var reserved int64
	defer func() {
		releaseRequestBodyMemory(ctx, reserved-result.charged)
		// Clear the socket read deadline on normal completion so keep-alive
		// connections remain clean for subsequent requests.
		if retErr == nil {
			_ = rc.SetReadDeadline(time.Time{})
		}
	}()

	capacity := min(capHint, chunkReadSize)
	if capacity <= 0 {
		capacity = requestBodyReadInitCap
	}
	var chunks [][]byte
	emptyReads := 0
	for {
		chunkSize := capacity
		if remaining := contentLength - total; remaining >= 0 && remaining < int64(chunkSize) {
			chunkSize = int(remaining) + 1
		}
		if err := reserveRequestBodyMemory(ctx, int64(chunkSize)); err != nil {
			return requestBodyBuffer{}, total, err
		}
		reserved += int64(chunkSize)
		chunk := make([]byte, chunkSize)
		used := 0
		var err error
		for used < len(chunk) && err == nil {
			_ = rc.SetReadDeadline(time.Now().Add(idleTimeout))
			var n int
			n, err = body.Read(chunk[used:])
			used += n
			if n > 0 {
				emptyReads = 0
			} else if err == nil {
				emptyReads++
				if emptyReads >= maxConsecutiveEmptyReads {
					err = io.ErrNoProgress
				}
			}
		}
		total += int64(used)
		if err != nil && !errors.Is(err, io.EOF) {
			if isRequestBodyReadTimeoutError(err) {
				return requestBodyBuffer{}, total, ErrRequestBodyReadIdleTimeout
			}
			return requestBodyBuffer{}, total, err
		}
		if used > 0 {
			chunks = append(chunks, chunk[:used])
		}
		if errors.Is(err, io.EOF) {
			if len(chunks) == 0 {
				return requestBodyBuffer{}, total, nil
			}
			if len(chunks) == 1 {
				return requestBodyBuffer{data: chunks[0], charged: int64(cap(chunks[0]))}, total, nil
			}
			if err := reserveRequestBodyMemory(ctx, total); err != nil {
				return requestBodyBuffer{}, total, err
			}
			reserved += total
			out := make([]byte, total)
			offset := 0
			for _, part := range chunks {
				offset += copy(out[offset:], part)
			}
			return requestBodyBuffer{data: out, charged: total}, total, nil
		}
		capacity = min(capacity*2, chunkReadSize)
	}
}

func readRequestBodyChunksWithTimerIdleTimeout(ctx context.Context, body io.ReadCloser, capHint int, contentLength int64, idleTimeout time.Duration) (result requestBodyBuffer, total int64, retErr error) {
	const (
		chunkReadSize            = 32 * 1024
		maxConsecutiveEmptyReads = 100
	)
	var reserved int64
	defer func() {
		releaseRequestBodyMemory(ctx, reserved-result.charged)
	}()

	initialChunk := min(capHint, chunkReadSize)
	if initialChunk <= 0 {
		initialChunk = requestBodyReadInitCap
	}
	if contentLength >= 0 && contentLength < int64(initialChunk) {
		initialChunk = int(contentLength) + 1
	}
	// Reserve the first chunk as a detached in-flight budget reservation before
	// launching the reader goroutine so an already-exhausted budget fails fast
	// without spawning background work. Detached reservations are NOT counted in
	// the request's bodyMemoryReservation.bytes, so even if the handler and
	// middleware exit on timeout/cancel, the shared budget remains charged until
	// the blocked reader goroutine actually exits and releases its buffer.
	firstDetached, err := reserveDetachedRequestBodyMemory(ctx, int64(initialChunk))
	if err != nil {
		return requestBodyBuffer{}, 0, err
	}

	ch := make(chan idleBodyReadChunk)
	done := make(chan struct{})

	go func() {
		activeDetached := firstDetached
		defer func() {
			activeDetached.Release()
			close(ch)
		}()
		emptyReads := 0
		capacity := initialChunk
		nextSize := initialChunk
		var readTotal int64
		var buf []byte
		for {
			if buf == nil {
				if activeDetached == nil {
					detached, reserveErr := reserveDetachedRequestBodyMemory(ctx, int64(nextSize))
					if reserveErr != nil {
						select {
						case ch <- idleBodyReadChunk{err: reserveErr}:
						case <-done:
						}
						return
					}
					activeDetached = detached
				}
				buf = make([]byte, nextSize)
			}
			n, err := body.Read(buf)
			if n > 0 {
				emptyReads = 0
				readTotal += int64(n)
			} else if err == nil {
				emptyReads++
				if emptyReads >= maxConsecutiveEmptyReads {
					err = io.ErrNoProgress
				} else {
					// Reuse buf and activeDetached on zero-byte non-error reads.
					select {
					case <-done:
						return
					default:
						continue
					}
				}
			}
			if n > 0 {
				chunk := idleBodyReadChunk{data: buf[:n], detached: activeDetached, err: err}
				select {
				case ch <- chunk:
					// Ownership of activeDetached transferred atomically to consumer.
					activeDetached = nil
					buf = nil
				case <-done:
					return
				}
			} else if err != nil {
				// Terminal zero-byte read (e.g. EOF probe or error): refund probe buffer immediately.
				activeDetached.Release()
				activeDetached = nil
				buf = nil
				select {
				case ch <- idleBodyReadChunk{err: err}:
				case <-done:
					return
				}
			}
			if err != nil {
				return
			}
			capacity = min(capacity*2, chunkReadSize)
			nextSize = capacity
			if contentLength >= 0 {
				if remaining := contentLength - readTotal; remaining >= 0 && remaining < int64(nextSize) {
					nextSize = int(remaining) + 1
				}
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

	var chunks [][]byte
	assemble := func() (requestBodyBuffer, int64, error) {
		if len(chunks) == 0 {
			return requestBodyBuffer{}, total, nil
		}
		if len(chunks) == 1 {
			return requestBodyBuffer{data: chunks[0], charged: int64(cap(chunks[0]))}, total, nil
		}
		if err := reserveRequestBodyMemory(ctx, total); err != nil {
			return requestBodyBuffer{}, total, err
		}
		reserved += total
		out := make([]byte, total)
		offset := 0
		for _, part := range chunks {
			offset += copy(out[offset:], part)
		}
		return requestBodyBuffer{data: out, charged: total}, total, nil
	}

	var ctxDone <-chan struct{}
	if ctx != nil {
		ctxDone = ctx.Done()
	}

	for {
		select {
		case <-timer.C:
			abortRead()
			return requestBodyBuffer{}, total, ErrRequestBodyReadIdleTimeout
		case <-ctxDone:
			abortRead()
			select {
			case <-timer.C:
				return requestBodyBuffer{}, total, ErrRequestBodyReadIdleTimeout
			default:
			}
			if !time.Now().Before(idleDeadline) {
				return requestBodyBuffer{}, total, ErrRequestBodyReadIdleTimeout
			}
			return requestBodyBuffer{}, total, ctx.Err()
		case chunk, ok := <-ch:
			if !ok {
				return assemble()
			}
			if chunk.detached != nil {
				adopted, adoptErr := chunk.detached.Adopt(ctx)
				if adoptErr != nil {
					abortRead()
					return requestBodyBuffer{}, total, adoptErr
				}
				reserved += adopted
			}
			if len(chunk.data) > 0 {
				chunks = append(chunks, chunk.data)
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
					return assemble()
				}
				if isRequestBodyReadTimeoutError(chunk.err) {
					return requestBodyBuffer{}, total, ErrRequestBodyReadIdleTimeout
				}
				return requestBodyBuffer{}, total, chunk.err
			}
		}
	}
}

// readRequestBodyChunksWithBudget reads into independently sized chunks and
// assembles them once, reserving against the shared ingress memory budget
// before each allocation. Content-Length is only an allocation hint; EOF and
// wrapped readers (for example, http.MaxBytesReader) still determine the body
// boundary.
func readRequestBodyChunksWithBudget(ctx context.Context, reader io.Reader, capacity int, contentLength int64) (result requestBodyBuffer, bytesRead int64, retErr error) {
	const maxConsecutiveEmptyReads = 100
	var reserved int64
	defer func() {
		// Chunks and the EOF probe are temporary once the final buffer is
		// assembled. On failure there is no result, so refund all allocations.
		releaseRequestBodyMemory(ctx, reserved-result.charged)
	}()
	var chunks [][]byte
	total, emptyReads := 0, 0
	for {
		chunkSize := capacity
		if remaining := contentLength - int64(total); remaining >= 0 && remaining < int64(chunkSize) {
			// Leave room to observe EOF or data beyond the size hint.
			chunkSize = int(remaining) + 1
		}
		if err := reserveRequestBodyMemory(ctx, int64(chunkSize)); err != nil {
			return requestBodyBuffer{}, int64(total), err
		}
		reserved += int64(chunkSize)
		chunk := make([]byte, chunkSize)
		used := 0
		var err error
		for used < len(chunk) && err == nil {
			if ctx != nil {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return requestBodyBuffer{}, int64(total + used), ctxErr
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
			return requestBodyBuffer{}, int64(total), err
		}
		if ctx != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return requestBodyBuffer{}, int64(total), ctxErr
			}
		}
		if used > 0 {
			chunks = append(chunks, chunk[:used])
		}
		if err == io.EOF {
			if len(chunks) == 0 {
				return requestBodyBuffer{}, int64(total), nil
			}
			if len(chunks) == 1 {
				return requestBodyBuffer{data: chunks[0], charged: int64(cap(chunks[0]))}, int64(total), nil
			}
			if err := reserveRequestBodyMemory(ctx, int64(total)); err != nil {
				return requestBodyBuffer{}, int64(total), err
			}
			reserved += int64(total)
			body := make([]byte, total)
			offset := 0
			for _, part := range chunks {
				offset += copy(body[offset:], part)
			}
			return requestBodyBuffer{data: body, charged: int64(total)}, int64(total), nil
		}
		capacity = min(capacity*2, requestBodyReadMaxInitCap)
	}
}

const jsonUTF8BOMLen = 3

// ReadLenientJSONRequestBodyWithPrealloc reads and decompresses a request body,
// escapes raw control bytes only while inside JSON strings, and enforces a normalized size limit.
func ReadLenientJSONRequestBodyWithPrealloc(req *http.Request, maxNormalizedBytes int64) ([]byte, error) {
	if req == nil {
		return nil, nil
	}
	body, err := readRequestBodyWithBudget(req)
	if err != nil {
		return nil, err
	}
	normalized, err := normalizeLenientJSONRequestBody(req.Context(), body.data, maxNormalizedBytes)
	if err != nil || normalized.charged > 0 {
		body.release(req.Context())
	}
	return normalized.data, err
}

func NormalizeLenientJSONRequestBody(body []byte, maxNormalizedBytes int64) ([]byte, error) {
	normalized, err := normalizeLenientJSONRequestBody(context.Background(), body, maxNormalizedBytes)
	return normalized.data, err
}

func normalizeLenientJSONRequestBody(ctx context.Context, body []byte, maxNormalizedBytes int64) (requestBodyBuffer, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return requestBodyBuffer{}, err
		}
	}
	// The route limit governs the normalized size; callers that pass zero fall
	// back to the package default. The clamp to maxDecompressedBodySize used to
	// cap every JSON route at 64 MB regardless of configuration, which rejected
	// legitimate large bodies (e.g. multi-image base64 screenshots) on routes
	// configured for 512 MB. Decompression-bomb protection lives in
	// decompressRequestBodyWithBudget, which still enforces maxDecompressedBodySize.
	if maxNormalizedBytes <= 0 {
		maxNormalizedBytes = maxDecompressedBodySize
	}
	if len(body) >= jsonUTF8BOMLen && body[0] == 0xef && body[1] == 0xbb && body[2] == 0xbf {
		body = body[jsonUTF8BOMLen:]
	}
	if len(body) == 0 {
		return requestBodyBuffer{data: body}, nil
	}
	if int64(len(body)) > maxNormalizedBytes {
		return requestBodyBuffer{}, &http.MaxBytesError{Limit: maxNormalizedBytes}
	}

	normalizedSize := int64(len(body))
	inString, escaped := false, false
	for _, b := range body {
		if inString && (b < 0x20 || b == 0x7f) {
			if maxNormalizedBytes-normalizedSize < 5 {
				return requestBodyBuffer{}, &http.MaxBytesError{Limit: maxNormalizedBytes}
			}
			normalizedSize += 5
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
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return requestBodyBuffer{}, err
		}
	}
	if normalizedSize == int64(len(body)) {
		return requestBodyBuffer{data: body}, nil
	}
	if err := reserveRequestBodyMemory(ctx, normalizedSize); err != nil {
		return requestBodyBuffer{}, err
	}
	// Allocate once after counting expansion, so escaped control bytes cannot
	// bypass the ingress budget through append's geometric capacity growth.
	out := make([]byte, 0, int(normalizedSize))
	inString, escaped = false, false
	const hex = "0123456789abcdef"
	for _, b := range body {
		if inString && (b < 0x20 || b == 0x7f) {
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
		out = append(out, b)
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			releaseRequestBodyMemory(ctx, normalizedSize)
			return requestBodyBuffer{}, err
		}
	}
	return requestBodyBuffer{data: out, charged: normalizedSize}, nil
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
	body, err := decompressRequestBodyWithBudget(context.Background(), encoding, raw)
	return body.data, err
}

func decompressRequestBodyWithBudget(ctx context.Context, encoding string, raw []byte) (requestBodyBuffer, error) {
	var reader io.Reader
	switch encoding {
	case "zstd":
		if err := reserveRequestBodyMemory(ctx, maxRequestZstdWindowSize); err != nil {
			return requestBodyBuffer{}, err
		}
		defer releaseRequestBodyMemory(ctx, maxRequestZstdWindowSize)
		dec, err := zstd.NewReader(bytes.NewReader(raw),
			zstd.WithDecoderConcurrency(1),
			zstd.WithDecoderMaxWindow(maxRequestZstdWindowSize),
			zstd.WithDecoderMaxMemory(uint64(maxDecompressedBodySize)))
		if err != nil {
			return requestBodyBuffer{}, err
		}
		defer dec.Close()
		reader = dec
	case "gzip", "x-gzip":
		gr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return requestBodyBuffer{}, err
		}
		defer func() { _ = gr.Close() }()
		reader = gr
	case "deflate":
		zr, err := zlib.NewReader(bytes.NewReader(raw))
		if err != nil {
			return requestBodyBuffer{}, err
		}
		defer func() { _ = zr.Close() }()
		reader = zr
	default:
		return requestBodyBuffer{}, errors.New("unsupported Content-Encoding")
	}
	decoded, _, err := readRequestBodyChunksWithBudget(ctx, io.LimitReader(reader, maxDecompressedBodySize+1), requestBodyReadInitCap, -1)
	if err != nil {
		return requestBodyBuffer{}, err
	}
	if int64(len(decoded.data)) > maxDecompressedBodySize {
		decoded.release(ctx)
		return requestBodyBuffer{}, &http.MaxBytesError{Limit: maxDecompressedBodySize}
	}
	return decoded, nil
}
