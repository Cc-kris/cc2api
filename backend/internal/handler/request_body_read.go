package handler

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

const opsRequestBodyDiagnosticsKey = "ops_request_body_diagnostics"

type requestBodyDiagnostics struct {
	Kind           string `json:"kind"`
	ContentLength  int64  `json:"content_length"`
	BytesRead      int64  `json:"bytes_read"`
	ReadDurationMs int64  `json:"read_duration_ms"`
	Encoding       string `json:"encoding,omitempty"`
}

func readRequestBodyWithDiagnostics(c *gin.Context) ([]byte, error) {
	startedAt := time.Now()
	body, err := httputil.ReadRequestBodyWithPrealloc(c.Request)
	if err != nil {
		setOpsRequestBodyDiagnostics(c, err, time.Since(startedAt))
		return body, err
	}
	body, err = httputil.NormalizeLenientJSONRequestBody(body, middleware.GatewayRequestBodyLimit(c))
	if err != nil {
		setOpsRequestBodyDiagnostics(c, err, time.Since(startedAt))
		return nil, err
	}
	// V03-R11 审计：在任何改写之前记下客户端请求的推理强度（只读）。
	service.CaptureRequestedReasoningEffort(c, body)
	return body, err
}

func requestBodyReadClientMessage(err error) string {
	if err == nil {
		return "Failed to read request body"
	}
	if _, ok := extractMaxBytesError(err); ok {
		return "Failed to read request body"
	}
	info, ok := httputil.RequestBodyReadErrorInfo(err)
	if !ok || info == nil {
		return "Failed to read request body"
	}
	switch info.Kind {
	case httputil.RequestBodyReadClientDisconnected:
		return "Request body upload was interrupted before completion"
	case httputil.RequestBodyReadIncompleteBody:
		return "Request body is incomplete"
	case httputil.RequestBodyReadTimeout:
		return "Request body upload timed out"
	case httputil.RequestBodyUnsupportedEncoding:
		return "Unsupported request Content-Encoding"
	case httputil.RequestBodyDecodeFailed:
		return "Failed to decode request body"
	default:
		return "Failed to read request body"
	}
}

func setOpsRequestBodyDiagnostics(c *gin.Context, err error, readDuration time.Duration) {
	if c == nil || err == nil {
		return
	}
	diagnostics := requestBodyDiagnostics{
		Kind:           "read_failed",
		ContentLength:  -1,
		ReadDurationMs: readDuration.Milliseconds(),
	}
	if c.Request != nil {
		diagnostics.ContentLength = c.Request.ContentLength
	}
	// These diagnostics are persisted to Ops. Store error and encoding
	// categories instead of raw decoder errors or header values.
	if _, ok := extractMaxBytesError(err); ok {
		diagnostics.Kind = "too_large"
	} else if info, ok := httputil.RequestBodyReadErrorInfo(err); ok {
		diagnostics.Kind = string(info.Kind)
		diagnostics.BytesRead = info.BytesRead
		diagnostics.ContentLength = info.ContentLength
		if strings.TrimSpace(info.Encoding) != "" {
			diagnostics.Encoding = requestContentEncodingCategory(info.Encoding)
		}
	}
	c.Set(opsRequestBodyDiagnosticsKey, diagnostics)
}

func requestBodyDiagnosticsErrorBody(responseBody string, diagnostics any) string {
	if diagnostics == nil {
		return responseBody
	}
	payload := map[string]any{
		"response":    json.RawMessage(responseBody),
		"diagnostics": diagnostics,
	}
	if !json.Valid([]byte(responseBody)) {
		payload["response"] = responseBody
	}
	out, err := json.Marshal(payload)
	if err != nil {
		return responseBody
	}
	return string(out)
}

func writeRequestBodyReadError(c *gin.Context, status int, errType string, err error, write func(status int, errType string, message string)) {
	if write == nil {
		return
	}
	if maxErr, ok := extractMaxBytesError(err); ok {
		write(http.StatusRequestEntityTooLarge, errType, buildBodyTooLargeMessage(maxErr.Limit))
		return
	}
	write(status, errType, requestBodyReadClientMessage(err))
}
