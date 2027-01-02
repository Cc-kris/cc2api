package handler

import (
	"encoding/json"
	"errors"
	"mime"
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
	var (
		body []byte
		err  error
	)
	// 仅对 JSON 请求体做宽容规范化；multipart/form-data 等二进制请求体必须原样保留。
	// 否则文件数据里的引号会打开 JSON 字符串状态，把结尾 boundary 前的 CRLF
	// 转义成 \u000d\u000a，multipart 解析报 "read multipart field image: unexpected EOF"。
	// JSON 规范化走 ReadLenientJSONRequestBodyWithPrealloc，确保共享实例级内存预算并及时退还中间缓冲。
	if requestHasJSONContentType(c.Request) {
		body, err = httputil.ReadLenientJSONRequestBodyWithPrealloc(c.Request, middleware.GatewayRequestBodyLimit(c))
	} else {
		body, err = httputil.ReadRequestBodyWithPrealloc(c.Request)
	}
	if err != nil {
		setOpsRequestBodyDiagnostics(c, err, time.Since(startedAt))
		return nil, err
	}
	// V03-R11 审计：在任何改写之前记下客户端请求的推理强度（只读）。
	service.CaptureRequestedReasoningEffort(c, body)
	return body, nil
}

func requestHasJSONContentType(req *http.Request) bool {
	if req == nil {
		return false
	}
	ct := req.Header.Get("Content-Type")
	if strings.TrimSpace(ct) == "" {
		// 未声明 Content-Type 时保持旧行为（做规范化），兼容省略头部的 JSON 客户端。
		return true
	}
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return false
	}
	return mediaType == "application/json" || strings.HasSuffix(mediaType, "+json")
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
	if errors.Is(err, httputil.ErrRequestBodyMemoryBudget) {
		diagnostics.Kind = httputil.RequestBodyReadErrorMemoryBudget
	} else if _, ok := extractMaxBytesError(err); ok {
		diagnostics.Kind = "too_large"
	} else if info, ok := httputil.RequestBodyReadErrorInfo(err); ok {
		diagnostics.Kind = string(info.Kind)
		diagnostics.BytesRead = info.BytesRead
		diagnostics.ContentLength = info.ContentLength
		if strings.TrimSpace(info.Encoding) != "" {
			diagnostics.Encoding = httputil.RequestContentEncodingCategory(info.Encoding)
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
