package httputil

import (
	"errors"
	"fmt"
	"io"
	"math"
)

var ErrUpstreamResponseBodyTooLarge = errors.New("upstream response body too large")

// ReadUpstreamResponseBodyLimited returns the whole response or a size error,
// reading at most one byte beyond a positive maxBytes to detect truncation.
func ReadUpstreamResponseBodyLimited(reader io.Reader, maxBytes int64) ([]byte, error) {
	if reader == nil {
		return nil, errors.New("response body is nil")
	}
	if maxBytes <= 0 {
		return nil, errors.New("response body limit must be positive")
	}
	readLimit := maxBytes
	if readLimit < math.MaxInt64 {
		readLimit++
	}
	body, err := io.ReadAll(io.LimitReader(reader, readLimit))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > maxBytes {
		return nil, fmt.Errorf("%w: limit=%d", ErrUpstreamResponseBodyTooLarge, maxBytes)
	}
	return body, nil
}
