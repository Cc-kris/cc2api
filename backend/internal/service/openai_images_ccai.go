package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
)

// Rate limit constants for image generation
const (
	openAIImageCapabilityLossReason = "capability_loss"
)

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
func newOpenAIUpstreamFailoverError(statusCode int, headers http.Header, body []byte, msg string, retryable bool) *UpstreamFailoverError {
	requestScopedCapacity := isOpenAIRequestScopedCapacityShed(msg, body)
	err := &UpstreamFailoverError{
		StatusCode:             statusCode,
		ResponseBody:           body,
		ResponseHeaders:        headers.Clone(),
		RetryableOnSameAccount: retryable || requestScopedCapacity,
		RequestScopedTransient: requestScopedCapacity,
	}
	if requestScopedCapacity {
		err.SameAccountRetryDelay = openAIRequestScopedRetryDelay(headers, body)
	}
	if isOpenAIRequestBodyTooLargeError(statusCode, msg, body) {
		err.RetryableOnSameAccount = false
		err.SameAccountRetryBudgetExhausted = true
		err.RequestScopedTransient = false
		err.Scope = GatewayFailureScopeAccount
		err.Reason = openAIRequestBodyTooLargeReason
		err.NextAccountAction = NextAccountRetry
		err.ClientStatusCode = http.StatusRequestEntityTooLarge
		err.ClientMessage = OpenAIRequestBodyTooLargeClientMessage
	}
	if isOpenAIHTTPUpstreamAccessStateError(statusCode, msg, body) {
		// Provider-side account/workspace/organization state: rotate the
		// credential and let the durable account state record the disable.
		err.RetryableOnSameAccount = false
		err.RequestScopedTransient = false
		err.Stage = GatewayFailureStageAccountAuth
		err.Scope = GatewayFailureScopeAccount
		err.Reason = GatewayFailureReason("account_auth_error")
		err.NextAccountAction = NextAccountRetry
		err.ClientStatusCode = http.StatusBadGateway
		err.ClientMessage = openAIUpstreamAccessUnavailableClientMessage
	} else if requestScopedCapacity {
		err.ClientStatusCode = http.StatusServiceUnavailable
		err.ClientMessage = openAICapacityShedClientMessage(msg, body)
	}
	return err
}

// newOpenAIAccountFailoverError builds the classified failover error for a
// selected account. Non-shadow OpenAI OAuth/SetupToken 429s keep the request on
// the same account for the gateway's bounded retry window and carry its
// deadline/delay to the handler.
func (s *OpenAIGatewayService) newOpenAIAccountFailoverError(account *Account, statusCode int, headers http.Header, body []byte, msg string, shouldDisable, retryable bool) *UpstreamFailoverError {
	return s.newOpenAIAccountFailoverErrorWithClassificationHeaders(account, statusCode, headers, headers, body, msg, shouldDisable, retryable)
}

func (s *OpenAIGatewayService) newOpenAIAccountFailoverErrorWithClassificationHeaders(
	account *Account,
	statusCode int,
	headers http.Header,
	classificationHeaders http.Header,
	body []byte,
	msg string,
	shouldDisable bool,
	retryable bool,
) *UpstreamFailoverError {
	oauth429Retry := s.shouldRetryOpenAIOAuth429OnSameAccountWithResponse(account, statusCode, shouldDisable, classificationHeaders, body)
	err := newOpenAIUpstreamFailoverError(statusCode, headers, body, msg, retryable || oauth429Retry)
	if shouldDisable && account != nil && account.Platform == PlatformOpenAI && err.RequestScopedTransient {
		// An explicit model-cooldown rule matched this capacity shed: stop
		// retrying the cooled-down account and switch immediately.
		err.RetryableOnSameAccount = false
	}
	if oauth429Retry {
		err.SameAccountRetryDeadline = s.openAIOAuth429RetryDeadline(account)
		err.SameAccountRetryDelay = openAIOAuth429SameAccountRetryDelay(headers, err.SameAccountRetryDeadline)
	}
	return err
}

const openAIUpstreamAccessUnavailableClientMessage = "Upstream access is temporarily unavailable, please retry later"

// 5. isOpenAIHTTPUpstreamAccessStateError 适配
// 本地有 hasOpenAIHTTPAccessStateCode、isUserContentRejectionBody 等
func isOpenAIHTTPUpstreamAccessStateError(_ int, msg string, body []byte) bool {
	return hasOpenAIHTTPAccessStateCode(body) && !isUserContentRejectionBody(body) && !isOpenAIContextWindowError(msg, body)
}

// 6. detachUpstreamContext 适配
// 生图是长耗时、且上游侧一旦开始就可能已产生成本的操作。客户端中途断开（甚至
// 在请求发出前就已断开）不得取消上游调用，否则会出现「上游已出图并计费、网关
// 记 502、用户不扣费」。因此这里对齐上游 detachUpstreamContext 的
// context.WithoutCancel 语义，只用一个有界生命周期兜底，而不复用本地通用
// detachedUpstreamLifecycle 的「响应前取消」保护——那是给普通请求用的。
func openAIImagesDetachUpstreamContext(ctx context.Context, timeout time.Duration) (context.Context, func()) {
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout <= 0 {
		timeout = 900 * time.Second
	}
	detachedCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	// The timer owns the hard lifetime. The returned release only stops the timer;
	// it must not cancel detachedCtx, because ForwardImages' defer runs while the
	// upstream transport (and tests) still observe that request context.
	timer := time.AfterFunc(timeout, cancel)
	return detachedCtx, func() { timer.Stop() }
}

// 8. opsUpstreamProxyID / opsUpstreamProxyName 的真实实现在 ops_upstream_context.go（V08-T39）。
// 原先这里的适配桩已移除，避免同名函数重复定义。

// 10. SetOpsUpstreamModel 的真实实现在 ops_upstream_context.go（V07-T50）。
// 原先这里的 no-op 适配已移除，避免同名函数重复定义。

// 11. OpsUpstreamErrorEvent ProxyID/ProxyName 适配
// 本地 OpsUpstreamErrorEvent 不支持 ProxyID/ProxyName 字段
// 在 openai_images.go 的所有调用处删除这两个字段

// 12. Images url→b64_json 回填见 openai_images_b64_backfill.go

func observedUpstreamResponseModel(c *gin.Context) string {
	return upstreamResponseModelObserverFromContext(c).Model()
}

// 本地 V03-R11 观测器只记录模型，不跟踪冲突标记；Images 路径当前也不消费该标记。
func observedUpstreamResponseModelConflict(c *gin.Context) bool {
	return false
}

// 14. 上游 SSE 流处理所需的有界行读取与队列预算（本地缺失）。
const (
	defaultSSEQueueMaxBytes = 8 << 20
	defaultSSEEventMaxLines = 4096
)

var errSSETransportLimit = errors.New("upstream SSE transport limit exceeded")

// sseQueueBudget bounds queued payload bytes in addition to the queue's event
// count. One producer and one consumer; release on dequeue so cancellation
// never depends on draining an abandoned queue.
type sseQueueBudget struct {
	limit     int64
	used      atomic.Int64
	available chan struct{}
}

func newSSEQueueBudget(_ *config.Config) *sseQueueBudget {
	return &sseQueueBudget{limit: defaultSSEQueueMaxBytes, available: make(chan struct{}, 1)}
}

func (b *sseQueueBudget) weight(size int) int64 {
	return min(int64(size), b.limit)
}

func (b *sseQueueBudget) acquire(size int, done <-chan struct{}) bool {
	weight := b.weight(size)
	for {
		select {
		case <-done:
			return false
		default:
		}
		used := b.used.Load()
		if weight <= b.limit-used && b.used.CompareAndSwap(used, used+weight) {
			return true
		}
		select {
		case <-done:
			return false
		case <-b.available:
		}
	}
}

func (b *sseQueueBudget) release(size int) {
	if size == 0 {
		return
	}
	b.used.Add(-b.weight(size))
	select {
	case b.available <- struct{}{}:
	default:
	}
}

type sseEventLimits struct {
	maxBytes int64
	maxLines int
	bytes    int64
	lines    int
}

func newSSEEventLimits(cfg *config.Config, maxLineSize int) *sseEventLimits {
	if maxLineSize <= 0 {
		maxLineSize = defaultMaxLineSize
	}
	return &sseEventLimits{maxBytes: int64(maxLineSize), maxLines: defaultSSEEventMaxLines}
}

func (l *sseEventLimits) observe(line []byte, wireBytes int) error {
	if len(bytes.TrimRight(line, "\r\n")) == 0 {
		l.bytes, l.lines = 0, 0
		return nil
	}
	if int64(wireBytes) > l.maxBytes-l.bytes || l.lines >= l.maxLines {
		return l.exceeded()
	}
	l.bytes += int64(wireBytes)
	l.lines++
	return nil
}

func (l *sseEventLimits) exceeded() error {
	return fmt.Errorf("%w: %w: SSE event exceeds %d bytes or %d lines", errSSETransportLimit, bufio.ErrTooLong, l.maxBytes, l.maxLines)
}

// boundedSSELineReader preserves original bytes (including CRLF and the final
// unterminated line) used by image passthrough, while bounding allocations.
type boundedSSELineReader struct {
	reader      *bufio.Reader
	maxLineSize int
	limits      *sseEventLimits
}

func newBoundedSSELineReader(reader io.Reader, cfg *config.Config) *boundedSSELineReader {
	maxLineSize := defaultMaxLineSize
	if cfg != nil && cfg.Gateway.MaxLineSize > 0 {
		maxLineSize = cfg.Gateway.MaxLineSize
	}
	return &boundedSSELineReader{reader: bufio.NewReader(reader), maxLineSize: maxLineSize, limits: newSSEEventLimits(cfg, maxLineSize)}
}

func (r *boundedSSELineReader) ReadLine() ([]byte, error) {
	var line []byte
	for {
		part, err := r.reader.ReadSlice('\n')
		if len(part) > r.maxLineSize-len(line) || (len(bytes.TrimRight(part, "\r\n")) != 0 || len(line) != 0) && int64(len(line)+len(part)) > r.limits.maxBytes-r.limits.bytes {
			return nil, r.limits.exceeded()
		}
		line = append(line, part...)
		if err == bufio.ErrBufferFull {
			continue
		}
		if len(line) > 0 {
			if limitErr := r.limits.observe(line, len(line)); limitErr != nil {
				return nil, limitErr
			}
		}
		return line, err
	}
}

// 17. normalizeCodexImagesResponse 保留本地 Codex 图片响应规范化：
// 上游会把该函数放在 openai_images.go；这里随其他本地适配一起放在 ccai 文件，
// 避免下次整文件对齐上游时再次丢失数量、大小和超时约束。
func (s *OpenAIGatewayService) normalizeCodexImagesResponse(
	ctx context.Context,
	body []byte,
	expectedImageCount int,
	targetSize string,
) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	normalizeCtx, cancel := context.WithTimeout(ctx, codexImageNormalizeTimeout)
	defer cancel()

	if len(body) > codexImageMaxResponseJSONBytes {
		return nil, fmt.Errorf("codex image response exceeds %d bytes", codexImageMaxResponseJSONBytes)
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("decode Codex image response: %w", err)
	}
	data, ok := payload["data"].([]any)
	if !ok || len(data) == 0 {
		return nil, fmt.Errorf("codex image response contains no data items")
	}
	if expectedImageCount > 0 && len(data) > expectedImageCount {
		return nil, fmt.Errorf("codex image response contains %d items; request expected at most %d", len(data), expectedImageCount)
	}
	if _, ok := payload["created"]; !ok {
		payload["created"] = time.Now().Unix()
	}

	totalImageBytes := 0
	urlDownloads := 0
	for index, raw := range data {
		item, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("codex image response data item %d is invalid", index)
		}
		if encoded := normalizeOpenAIImageBase64(firstNonEmptyString(
			item["b64_json"],
			item["base64"],
			item["image_base64"],
			item["result"],
		)); encoded != "" {
			normalizedEncoded, actualSize, normalizeErr := normalizeCodexImageOutputBase64(encoded, targetSize)
			if normalizeErr != nil {
				return nil, fmt.Errorf("normalize Codex image response data item %d: %w", index, normalizeErr)
			}
			encoded = normalizedEncoded
			imageBytes := base64.StdEncoding.DecodedLen(len(encoded))
			if imageBytes > openAIImageMaxDownloadBytes {
				return nil, fmt.Errorf("codex image response data item %d exceeds %d bytes", index, openAIImageMaxDownloadBytes)
			}
			totalImageBytes += imageBytes
			if totalImageBytes > codexImageMaxTotalBytes {
				return nil, fmt.Errorf("codex image response exceeds total image size %d", codexImageMaxTotalBytes)
			}
			setCodexImageResponseBase64(item, encoded)
			if actualSize != "" {
				item["size"] = actualSize
				item["output_format"] = "png"
			}
			continue
		}

		imageURL := strings.TrimSpace(firstNonEmptyString(item["url"], item["image_url"]))
		if imageURL == "" {
			return nil, fmt.Errorf("codex image response data item %d has no image bytes or URL", index)
		}
		if strings.HasPrefix(strings.ToLower(imageURL), "data:") {
			if encoded := normalizeOpenAIImageBase64(imageURL); encoded != "" {
				normalizedEncoded, actualSize, normalizeErr := normalizeCodexImageOutputBase64(encoded, targetSize)
				if normalizeErr != nil {
					return nil, fmt.Errorf("normalize Codex image response data item %d: %w", index, normalizeErr)
				}
				encoded = normalizedEncoded
				imageBytes := base64.StdEncoding.DecodedLen(len(encoded))
				if imageBytes > openAIImageMaxDownloadBytes {
					return nil, fmt.Errorf("codex image response data item %d exceeds %d bytes", index, openAIImageMaxDownloadBytes)
				}
				totalImageBytes += imageBytes
				if totalImageBytes > codexImageMaxTotalBytes {
					return nil, fmt.Errorf("codex image response exceeds total image size %d", codexImageMaxTotalBytes)
				}
				setCodexImageResponseBase64(item, encoded)
				if actualSize != "" {
					item["size"] = actualSize
					item["output_format"] = "png"
				}
				continue
			}
			return nil, fmt.Errorf("codex image response data item %d has invalid data URL", index)
		}
		urlDownloads++
		if urlDownloads > codexImageMaxURLDownloads {
			return nil, fmt.Errorf("codex image response contains more than %d downloadable URLs", codexImageMaxURLDownloads)
		}

		imageBytes, err := s.downloadImageResponseURL(normalizeCtx, imageURL)
		if err != nil {
			return nil, fmt.Errorf("download Codex image response data item %d: %w", index, err)
		}
		if len(imageBytes) == 0 || len(imageBytes) > openAIImageMaxDownloadBytes {
			return nil, fmt.Errorf("codex image response data item %d has invalid size %d", index, len(imageBytes))
		}
		imageBytes, actualSize, err := normalizeCodexImageOutputBytes(imageBytes, targetSize)
		if err != nil {
			return nil, fmt.Errorf("normalize Codex image response data item %d: %w", index, err)
		}
		totalImageBytes += len(imageBytes)
		if totalImageBytes > codexImageMaxTotalBytes {
			return nil, fmt.Errorf("codex image response exceeds total image size %d", codexImageMaxTotalBytes)
		}
		setCodexImageResponseBase64(item, base64.StdEncoding.EncodeToString(imageBytes))
		if actualSize != "" {
			item["size"] = actualSize
			item["output_format"] = "png"
		}
	}

	normalized, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode Codex image response: %w", err)
	}
	return normalized, nil
}

func setCodexImageResponseBase64(item map[string]any, encoded string) {
	item["b64_json"] = encoded
	delete(item, "url")
	delete(item, "image_url")
	delete(item, "base64")
	delete(item, "image_base64")
	delete(item, "result")
}

// downloadImageResponseURL is the single download path for image URLs returned by
// upstream responses. L10 Codex normalization and the Images url→b64_json backfill
// share it so one URL is fetched at most once and both apply the same SSRF policy.
func (s *OpenAIGatewayService) downloadImageResponseURL(ctx context.Context, imageURL string) ([]byte, error) {
	if s != nil && s.codexImageDownloader != nil {
		return s.codexImageDownloader(ctx, imageURL)
	}
	return s.downloadCodexImageResponseURL(ctx, imageURL)
}

func (s *OpenAIGatewayService) downloadCodexImageResponseURL(
	ctx context.Context,
	imageURL string,
) ([]byte, error) {
	if _, err := validateCodexImageDownloadURL(ctx, imageURL); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, imageURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "image/*,*/*;q=0.8")
	resp, err := defaultCodexImageDownloadHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp == nil || resp.Body == nil {
		return nil, fmt.Errorf("empty image download response")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("image download returned status %d", resp.StatusCode)
	}
	limited := io.LimitReader(resp.Body, openAIImageMaxDownloadBytes+1)
	imageBytes, err := io.ReadAll(limited)
	if err != nil {
		return nil, err
	}
	if len(imageBytes) == 0 {
		return nil, fmt.Errorf("image download returned an empty body")
	}
	if len(imageBytes) > openAIImageMaxDownloadBytes {
		return nil, fmt.Errorf("image download exceeds %d bytes", openAIImageMaxDownloadBytes)
	}
	// 只信字节嗅探结果，不看响应头的 Content-Type；且只接受 png/jpeg/webp/gif。
	if !isAllowedCodexImageContent(imageBytes) {
		return nil, fmt.Errorf("image download returned disallowed content %s", http.DetectContentType(imageBytes))
	}
	return imageBytes, nil
}
