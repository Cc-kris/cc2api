package handler

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestSetOpsRequestBodyDiagnostics_IncompleteBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	req, err := http.NewRequest(http.MethodPost, "/responses", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.ContentLength = 128
	c.Request = req

	setOpsRequestBodyDiagnostics(c, &httputil.RequestBodyReadError{
		Kind:          httputil.RequestBodyReadIncompleteBody,
		BytesRead:     42,
		ContentLength: 128,
		Err:           io.ErrUnexpectedEOF,
	}, 25*time.Millisecond)

	v, ok := c.Get(opsRequestBodyDiagnosticsKey)
	if !ok {
		t.Fatal("expected diagnostics context")
	}
	diag, ok := v.(requestBodyDiagnostics)
	if !ok {
		t.Fatalf("unexpected diagnostics type %T", v)
	}
	if diag.Kind != "incomplete_body" || diag.BytesRead != 42 || diag.ContentLength != 128 || diag.ReadDurationMs != 25 {
		t.Fatalf("unexpected diagnostics: %+v", diag)
	}
}

func TestOpsRequestBodyReadDiagnosticsContainOnlyMetadata(t *testing.T) {
	const (
		body   = "fixture-payload-marker"
		cause  = "fixture-read-error-marker"
		header = "fixture-encoding-marker"
	)
	for _, tc := range []struct {
		name, encoding, kind, encodingCategory string
		readErr                                error
	}{
		{"unsupported encoding", header, "unsupported_encoding", "other", nil},
		{"read failure", "X-Gzip", "read_failed", "gzip", errors.New(cause)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
			c.Request.Header.Set("Content-Encoding", tc.encoding)
			if tc.readErr != nil {
				c.Request.Body = io.NopCloser(io.MultiReader(strings.NewReader(body), iotest.ErrReader(tc.readErr)))
			}

			_, err := readRequestBodyWithDiagnostics(c)
			require.Error(t, err)
			if tc.readErr != nil {
				require.ErrorContains(t, err, cause)
			} else {
				require.ErrorContains(t, err, header)
			}
			diagnostics, exists := c.Get(opsRequestBodyDiagnosticsKey)
			require.True(t, exists)
			response := `{"error":{"message":"` + requestBodyReadClientMessage(err) + `"}}`
			logged := requestBodyDiagnosticsErrorBody(response, diagnostics)
			for _, marker := range []string{body, cause, header} {
				require.NotContains(t, logged, marker)
			}
			var payload struct {
				Response    json.RawMessage `json:"response"`
				Diagnostics map[string]any  `json:"diagnostics"`
			}
			require.NoError(t, json.Unmarshal([]byte(logged), &payload))
			require.JSONEq(t, response, string(payload.Response))
			require.IsType(t, float64(0), payload.Diagnostics["read_duration_ms"])
			require.Equal(t, map[string]any{
				"kind": tc.kind, "encoding": tc.encodingCategory,
				"content_length": float64(len(body)), "bytes_read": float64(len(body)),
				"read_duration_ms": payload.Diagnostics["read_duration_ms"],
			}, payload.Diagnostics)
		})
	}
}

func TestRequestBodyDiagnosticsErrorBody_WrapsResponse(t *testing.T) {
	body := `{"error":{"type":"invalid_request_error","message":"Request body is incomplete"}}`
	wrapped := requestBodyDiagnosticsErrorBody(body, requestBodyDiagnostics{Kind: "incomplete_body", BytesRead: 10})

	var payload map[string]any
	if err := json.Unmarshal([]byte(wrapped), &payload); err != nil {
		t.Fatalf("wrapped body should be json: %v", err)
	}
	if _, ok := payload["response"]; !ok {
		t.Fatalf("missing response: %s", wrapped)
	}
	diagnostics, ok := payload["diagnostics"].(map[string]any)
	if !ok {
		t.Fatalf("missing diagnostics: %s", wrapped)
	}
	if diagnostics["kind"] != "incomplete_body" {
		t.Fatalf("unexpected diagnostics: %#v", diagnostics)
	}
}

func TestRequestBodyReadClientMessage_UsesClassifiedMessage(t *testing.T) {
	msg := requestBodyReadClientMessage(&httputil.RequestBodyReadError{
		Kind: httputil.RequestBodyReadClientDisconnected,
		Err:  errors.New("client disconnected"),
	})
	if msg != "Request body upload was interrupted before completion" {
		t.Fatalf("unexpected message: %s", msg)
	}
}
