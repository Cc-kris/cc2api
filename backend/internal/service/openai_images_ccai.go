package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// Rate limit constants for image generation
const (
	openAIImageGenerationRateLimitKey    = "openai_image_generation"
	openAIImageRateLimitReason           = "rate_limit_exceeded"
	openAIImageCapabilityLossReason      = "capability_loss"
	openAICodexPlanGatedModelPhrase      = "model is not supported when using codex"
)


// isOpenAICodexPlanGatedModelError reports whether the upstream response is the
// deterministic Codex rejection of a plan-gated model on a ChatGPT account.
func isOpenAICodexPlanGatedModelError(statusCode int, body []byte) bool {
	if statusCode != 400 {
		return false
	}
	normalized := normalizeModelNotFoundBody(body)
	if normalized == "" {
		return false
	}
	return strings.Contains(normalized, openAICodexPlanGatedModelPhrase)
}

func normalizeModelNotFoundBody(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	normalized := strings.ToLower(string(body))
	normalized = strings.NewReplacer("_", " ", "-", " ", "\n", " ", "\r", " ", "\t", " ").Replace(normalized)
	return strings.Join(strings.Fields(normalized), " ")
}

// 适配层：本地网关与上游 Images 实现的差异桥接
// 注：本地已有 shouldFailoverOpenAIUpstreamResponse(ctx, statusCode, msg, body)，直接使用

// 2. handleFailoverSideEffects 适配
// 本地: func (s *OpenAIGatewayService) handleFailoverSideEffects(ctx, resp, account) bool
// 上游: 需要 (ctx, resp, account, respBody, model) bool
// 新增此方法，在 images 里改为调用它
func (s *OpenAIGatewayService) openAIImagesHandleFailoverSideEffects(ctx context.Context, resp *http.Response, account *Account, body []byte, model string) bool {
	return s.handleOpenAIAccountUpstreamError(ctx, account, resp.StatusCode, resp.Header, body, model)
}

// 3. doOpenAIUpstream 适配
// 本地没有 pluginManager，提供简单转发
func (s *OpenAIGatewayService) doOpenAIUpstream(req *http.Request, proxyURL string, account *Account) (*http.Response, error) {
	return s.httpUpstream.Do(req, proxyURL, account.ID, account.Concurrency)
}

// 4. newOpenAIAccountFailoverError 和 newOpenAIUpstreamFailoverError 适配
// 本地没有这两个方法，新增最小版本
func newOpenAIUpstreamFailoverError(statusCode int, headers http.Header, body []byte, msg string, retryable bool) *UpstreamFailoverError {
	err := &UpstreamFailoverError{
		StatusCode:             statusCode,
		ResponseBody:           body,
		ResponseHeaders:        headers.Clone(),
		RetryableOnSameAccount: retryable,
	}
	if isOpenAIHTTPUpstreamAccessStateError(statusCode, msg, body) {
		err.Reason = GatewayFailureReason("account_auth_error")
	}
	return err
}

func (s *OpenAIGatewayService) newOpenAIAccountFailoverError(account *Account, statusCode int, headers http.Header, body []byte, msg string, shouldDisable, retryable bool) *UpstreamFailoverError {
	return newOpenAIUpstreamFailoverError(statusCode, headers, body, msg, retryable)
}

// 5. isOpenAIHTTPUpstreamAccessStateError 适配
// 本地有 hasOpenAIHTTPAccessStateCode、isUserContentRejectionBody 等
func isOpenAIHTTPUpstreamAccessStateError(_ int, _ string, body []byte) bool {
	return hasOpenAIHTTPAccessStateCode(body) && !isUserContentRejectionBody(body) && !isOpenAIContextWindowErrorLocal("", body)
}

// 6. detachUpstreamContext 适配
// 本地: detachUpstreamContext(ctx) 单参版
// 上游需要: detachUpstreamContext(ctx, maxLifetime)
// 新增此方法供 images 调用
func openAIImagesDetachUpstreamContext(ctx context.Context, timeout time.Duration) (context.Context, func()) {
	if timeout <= 0 {
		timeout = 900 * time.Second
	}
	return detachUpstreamContextWithTimeout(ctx, timeout)
}

// 7. redactAgentIdentitySensitiveBody 适配
// 本地未实现，这里加 no-op 版本（T15 任务后续完成）
func (s *OpenAIGatewayService) redactAgentIdentitySensitiveBody(ctx context.Context, account *Account, body []byte) []byte {
	return body
}

// 8. opsUpstreamProxyID / opsUpstreamProxyName 适配
// 本地没有，这里提供适配版本
func opsUpstreamProxyID(account *Account) *int64 {
	if account == nil {
		return nil
	}
	return account.ProxyID
}

func opsUpstreamProxyName(account *Account) string {
	return ""
}

// 9. Context helper functions (上游新增，本地没有)
// ResolvedTargetPlatformFromContext 和 ResolvedUpstreamModelFromContext 本地无实现
// 提供 no-op 适配版本
func ResolvedTargetPlatformFromContext(ctx context.Context) (string, bool) {
	return "", false
}

func ResolvedUpstreamModelFromContext(ctx context.Context) (string, bool) {
	return "", false
}

// 10. SetOpsUpstreamModel (上游新增，本地无实现)
func SetOpsUpstreamModel(c *gin.Context, model string) {
	// no-op: 本地不需要记录上游模型到 ops context
}

// 11. OpsUpstreamErrorEvent ProxyID/ProxyName 适配
// 本地 OpsUpstreamErrorEvent 不支持 ProxyID/ProxyName 字段
// 在 openai_images.go 的所有调用处删除这两个字段

// 12. backfillOpenAIImagesB64JSON stub (上游 b64 回填，本地无实现)
func (s *OpenAIGatewayService) backfillOpenAIImagesB64JSON(ctx context.Context, account *Account, parsed *OpenAIImagesRequest, body []byte) []byte {
	return body
}

// 13. Agent Identity stubs (上游新增，本地无实现)
func (s *OpenAIGatewayService) isAgentIdentityAccount(ctx context.Context, account *Account) bool {
	return false
}

func isAgentIdentityTaskInvalidHTTPResponse(statusCode int, body []byte) bool {
	return false
}

func markAgentIdentityTaskRecoveryTried(ctx context.Context) context.Context {
	return ctx
}

func agentIdentityTaskRecoveryWasTried(ctx context.Context) bool {
	return false
}

func observedUpstreamResponseModel(c *gin.Context) string {
	return ""
}

func observedUpstreamResponseModelConflict(c *gin.Context) bool {
	return false
}

// 14. SSE reader stubs (上游 SSE 流处理所需，本地缺失)
type boundedSSELineReader struct{}

func newBoundedSSELineReader(r io.ReadCloser, cfg any) *boundedSSELineReader {
	return &boundedSSELineReader{}
}

func (r *boundedSSELineReader) ReadLine() ([]byte, error) {
	return nil, io.EOF
}

var errSSETransportLimit = io.EOF

type sseQueueBudget struct{}

func newSSEQueueBudget(cfg any) *sseQueueBudget {
	return &sseQueueBudget{}
}

func (b *sseQueueBudget) acquire(size int, done <-chan struct{}) bool {
	return true
}

func (b *sseQueueBudget) release(size int) {}

// 15. buildOpenAIAuthenticationHeaders 适配
func (s *OpenAIGatewayService) buildOpenAIAuthenticationHeaders(ctx context.Context, account *Account, token string) (http.Header, error) {
	headers := make(http.Header)
	if token != "" {
		headers.Set("Authorization", "Bearer "+token)
	}
	return headers, nil
}

// 16. recoverAgentIdentityTask stub (上游新增，本地无实现)
func (s *OpenAIGatewayService) recoverAgentIdentityTask(ctx context.Context, account *Account, expectedTaskID string) error {
	return nil
}

// 17. normalizeCodexImagesResponse stub
func (s *OpenAIGatewayService) normalizeCodexImagesResponse(ctx context.Context, body []byte, n int, responseFormat string) ([]byte, error) {
	return body, nil
}

// 18. Test helper stubs - only minimal needed for compilation
func (s *OpenAIGatewayService) downloadCodexImageResponseURL(ctx context.Context, imageURL string) ([]byte, error) {
	return nil, nil
}

