package service

import (
	"bytes"
	"context"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// sseStreamErrorEventError 已在 gateway_service.go 中声明（上游 SSE 流体内
// event:error 帧的错误类型），此处只复用它。

func (s *GatewayService) sseStreamErrorEventFailover(ctx context.Context, c *gin.Context, account *Account, resp *http.Response, rawData, model string, outputStarted bool) *UpstreamFailoverError {
	body := []byte(rawData)
	status := http.StatusForbidden
	if !outputStarted && gjson.GetBytes(body, "error.type").String() == "overloaded_error" {
		status = 529
	}
	synthetic := &http.Response{StatusCode: status, Header: resp.Header.Clone(), Body: io.NopCloser(bytes.NewReader(body))}
	s.handleFailoverSideEffects(ctx, synthetic, account)
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{Platform: account.Platform, AccountID: account.ID, AccountName: account.Name, ProxyID: opsUpstreamProxyID(account), ProxyName: opsUpstreamProxyName(account), UpstreamStatusCode: status, UpstreamRequestID: resp.Header.Get("x-request-id"), Kind: "stream_error", Message: sanitizeUpstreamErrorMessage(extractUpstreamErrorMessage(body))})
	return &UpstreamFailoverError{StatusCode: status, ResponseBody: body}
}
