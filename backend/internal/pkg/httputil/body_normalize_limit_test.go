package httputil

import (
	"net/http"
	"testing"
)

// Regression: a route configured with a large body limit (e.g. 512 MB) must not
// be silently clamped to the 64 MB decompressed-size default. Before this fix
// every JSON route was hard-capped at 64 MB, which rejected legitimate large
// bodies such as multi-image base64 screenshots with 413 "上传的图片太大".
func TestNormalizeLenientJSONRequestBody_honors_route_limit_above_default(t *testing.T) {
	// 66 MiB of valid JSON payload: a JSON string of 'a' characters.
	const bodySize = 66 << 20
	body := make([]byte, 0, bodySize+8)
	body = append(body, `{"input":"`...)
	pad := make([]byte, bodySize-len(body)-2)
	for i := range pad {
		pad[i] = 'a'
	}
	body = append(body, pad...)
	body = append(body, '"', '}')

	if int64(len(body)) <= defaultMaxDecompressedBodySize {
		t.Fatalf("test body too small: %d", len(body))
	}

	out, err := NormalizeLenientJSONRequestBody(body, 512<<20)
	if err != nil {
		var maxErr *http.MaxBytesError
		if ok := asMaxBytes(err, &maxErr); ok {
			t.Fatalf("body rejected at limit %d although route limit is 512MB", maxErr.Limit)
		}
		t.Fatalf("unexpected error: %v", err)
	}
	if int64(len(out)) != int64(len(body)) {
		t.Fatalf("normalized length mismatch: got %d want %d", len(out), len(body))
	}

	// The same body must still be rejected when the route limit is lower.
	if _, err := NormalizeLenientJSONRequestBody(body, 1<<20); err == nil {
		t.Fatal("expected rejection when route limit is 1MB")
	}
}

func asMaxBytes(err error, target **http.MaxBytesError) bool {
	for err != nil {
		if e, ok := err.(*http.MaxBytesError); ok {
			*target = e
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}
