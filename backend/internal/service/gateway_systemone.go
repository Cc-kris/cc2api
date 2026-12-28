package service

import (
	"context"
	"errors"
	"fmt"
	"math"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/typesafe"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

type SystemOneForwardResult struct {
	ForwardResult
	StatusCode  int
	Body        []byte
	ContentType string
}

type SystemOneUpstreamError struct {
	StatusCode int
}

const TypeSafeCredentialRejectedReason GatewayFailureReason = "typesafe_api_key_rejected"

var systemOneTransportFailoverBody = []byte(`{"error":{"type":"upstream_error","message":"TypeSafe upstream transport unavailable"}}`)

func (e *SystemOneUpstreamError) Error() string {
	return fmt.Sprintf("typesafe upstream rejected request with status %d", e.StatusCode)
}

func (s *GatewayService) ForwardSystemOne(ctx context.Context, c *gin.Context, account *Account, body []byte) (*SystemOneForwardResult, error) {
	started := time.Now()
	if account == nil || !account.IsTypeSafe() || account.Type != AccountTypeAPIKey {
		return nil, errors.New("invalid typesafe account")
	}
	key := account.GetTypeSafeAPIKey()
	if key == "" {
		return nil, errors.New("typesafe api key is missing")
	}
	baseURL, err := s.validateUpstreamBaseURL(account.GetTypeSafeBaseURL())
	if err != nil {
		return nil, err
	}
	req, err := typesafe.NewSystemOneRequest(ctx, baseURL, key, body)
	if err != nil {
		return nil, err
	}
	upstreamURL := req.URL.Scheme + "://" + req.URL.Host + req.URL.Path
	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	resp, err := s.httpUpstream.Do(req, proxyURL, account.ID, account.Concurrency)
	if err != nil {
		return nil, s.handleSystemOneTransportError(ctx, c, account, err, upstreamURL)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, s.handleSystemOneErrorResponse(ctx, c, account, resp, upstreamURL)
	}

	decoded, err := typesafe.DecodeSystemOneResponse(resp.Body)
	if err != nil {
		// The upstream accepted (and may have charged) this request but the
		// gateway cannot relay it; keep an ops trail for reconciliation.
		setOpsUpstreamError(c, resp.StatusCode, err.Error(), "")
		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			Passthrough:        true,
			ProxyID:            opsUpstreamProxyID(account),
			ProxyName:          opsUpstreamProxyName(account),
			Platform:           account.Platform,
			AccountID:          account.ID,
			AccountName:        account.Name,
			UpstreamStatusCode: resp.StatusCode,
			UpstreamRequestID:  resp.Header.Get("x-request-id"),
			UpstreamURL:        upstreamURL,
			Kind:               "response_error",
			Message:            err.Error(),
		})
		return nil, err
	}
	requestID := resp.Header.Get("x-request-id")
	usage := ClaudeUsage{InputTokens: decoded.Usage.InputTokens, OutputTokens: decoded.Usage.OutputTokens}
	clampSystemOneUsageTokensForStorage(account, requestID, &usage)
	return &SystemOneForwardResult{
		ForwardResult: ForwardResult{
			RequestID:             requestID,
			UpstreamHeaders:       resp.Header.Clone(),
			Usage:                 usage,
			Model:                 typesafe.JevLatestModel,
			UpstreamResponseModel: decoded.Model,
			Duration:              time.Since(started),
		},
		StatusCode:  resp.StatusCode,
		Body:        decoded.Body,
		ContentType: systemOneResponseContentType(resp.Header.Get("Content-Type")),
	}, nil
}

// handleSystemOneTransportError records ops diagnostics and fails over on
// transport/upstream-timeout errors while respecting client cancellation.
func (s *GatewayService) handleSystemOneTransportError(ctx context.Context, c *gin.Context, account *Account, err error, upstreamURL string) error {
	if errors.Is(err, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)) {
		return err
	}
	safeErr := sanitizeUpstreamErrorMessage(err.Error())
	setOpsUpstreamError(c, 0, safeErr, "")
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		Passthrough:        true,
		ProxyID:            opsUpstreamProxyID(account),
		ProxyName:          opsUpstreamProxyName(account),
		Platform:           account.Platform,
		AccountID:          account.ID,
		AccountName:        account.Name,
		UpstreamStatusCode: 0,
		UpstreamURL:        upstreamURL,
		Kind:               "request_error",
		Message:            safeErr,
	})
	if errors.Is(err, context.DeadlineExceeded) && ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return err
	}
	return &UpstreamFailoverError{
		StatusCode:   http.StatusBadGateway,
		ResponseBody: systemOneTransportFailoverBody,
	}
}

// IsSystemOneRequestErrorStatus reports upstream statuses that describe the
// caller's own payload (malformed, unprocessable, or too large).
func IsSystemOneRequestErrorStatus(status int) bool {
	switch status {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return true
	default:
		return false
	}
}

// handleSystemOneErrorResponse applies the shared account error policy to a
// non-2xx System One response. 400/413/422 describe the caller's own payload, so
// they never touch account state (a tenant must not be able to disable an
// account with bad input) and are not retried elsewhere. Every other status
// goes through the account error policy (custom error codes, temporary
// unschedulable rules, pool mode) and fails over when the status is retryable
// or the policy took the account out of rotation.
func (s *GatewayService) handleSystemOneErrorResponse(ctx context.Context, c *gin.Context, account *Account, resp *http.Response, upstreamURL string) error {
	respBody, _ := s.readGatewayUpstreamErrorBody(resp)
	upstreamMsg := sanitizeUpstreamErrorMessage(strings.TrimSpace(extractUpstreamErrorMessage(respBody)))
	setOpsUpstreamError(c, resp.StatusCode, upstreamMsg, "")
	event := OpsUpstreamErrorEvent{
		Passthrough:        true,
		ProxyID:            opsUpstreamProxyID(account),
		ProxyName:          opsUpstreamProxyName(account),
		Platform:           account.Platform,
		AccountID:          account.ID,
		AccountName:        account.Name,
		UpstreamStatusCode: resp.StatusCode,
		UpstreamRequestID:  resp.Header.Get("x-request-id"),
		UpstreamURL:        upstreamURL,
		Kind:               "http_error",
		Message:            upstreamMsg,
	}

	if IsSystemOneRequestErrorStatus(resp.StatusCode) {
		appendOpsUpstreamError(c, event)
		return &SystemOneUpstreamError{StatusCode: resp.StatusCode}
	}

	shouldDisable := false
	if s.rateLimitService != nil {
		shouldDisable = s.rateLimitService.HandleUpstreamError(ctx, account, resp.StatusCode, resp.Header, respBody, typesafe.JevLatestModel)
	}
	if !shouldDisable && !s.shouldFailoverUpstreamError(ctx, resp.StatusCode) {
		appendOpsUpstreamError(c, event)
		return &SystemOneUpstreamError{StatusCode: resp.StatusCode}
	}

	event.Kind = "failover"
	appendOpsUpstreamError(c, event)
	failoverErr := &UpstreamFailoverError{
		StatusCode:             resp.StatusCode,
		ResponseBody:           respBody,
		ResponseHeaders:        resp.Header.Clone(),
		RetryableOnSameAccount: !shouldDisable && account.IsPoolMode() && account.IsPoolModeRetryableStatus(resp.StatusCode),
	}
	if resp.StatusCode == http.StatusUnauthorized {
		failoverErr.Stage = GatewayFailureStageAccountAuth
		failoverErr.Scope = GatewayFailureScopeAccount
		failoverErr.Reason = TypeSafeCredentialRejectedReason
		failoverErr.NextAccountAction = NextAccountRetry
	}
	return failoverErr
}

// systemOneResponseContentType keeps the upstream JSON media type (and its
// charset) but never relays a non-JSON type for a body already validated as
// JSON, so the gateway origin cannot be made to serve it as HTML.
func systemOneResponseContentType(raw string) string {
	mediaType, _, err := mime.ParseMediaType(strings.TrimSpace(raw))
	if err != nil {
		return "application/json"
	}
	if mediaType == "application/json" || (strings.HasPrefix(mediaType, "application/") && strings.HasSuffix(mediaType, "+json")) {
		return strings.TrimSpace(raw)
	}
	return "application/json"
}

// fallbackTypeSafeBillingModel ensures TypeSafe usage falls back to jev-latest
// when a composite alias has no explicit channel or catalog pricing.
func (s *GatewayService) fallbackTypeSafeBillingModel(ctx context.Context, apiKey *APIKey, account *Account, _ *ForwardResult, billingModel string) string {
	if account == nil || !account.IsTypeSafe() {
		return billingModel
	}
	trimmed := strings.TrimSpace(billingModel)
	if trimmed == "" {
		return typesafe.JevLatestModel
	}
	if strings.EqualFold(trimmed, typesafe.JevLatestModel) {
		return trimmed
	}
	if s.resolveChannelPricing(ctx, trimmed, apiKey) != nil {
		return trimmed
	}
	if s.billingService != nil {
		if _, err := s.billingService.GetModelPricing(trimmed); err == nil {
			return trimmed
		}
	}
	return typesafe.JevLatestModel
}

func isServableTypeSafeAccount(acc *Account) bool {
	return acc != nil && acc.IsTypeSafe() && acc.Type == AccountTypeAPIKey && acc.IsSchedulable()
}

// maxSystemOneStorageTokensPerField caps each persisted System One token column
// to math.MaxInt32/4 (536,870,911) so that the intra-row sum of all four INT4
// token columns (input + output + cache_creation + cache_read) stays <=
// 2,147,483,644 (< math.MaxInt32) and cannot overflow PostgreSQL INT4 sums.
const maxSystemOneStorageTokensPerField = math.MaxInt32 / 4

// clampSystemOneUsageTokensForStorage keeps billing and usage_logs persistence
// strictly consistent when an upstream System One response reports tokens above
// the safe PostgreSQL INT4 per-field cap while preserving pkg/typesafe's 1<<40
// decoder contract.
func clampSystemOneUsageTokensForStorage(account *Account, requestID string, usage *ClaudeUsage) {
	if usage == nil {
		return
	}
	rawIn, rawOut := usage.InputTokens, usage.OutputTokens
	rawCacheCreate, rawCacheRead := usage.CacheCreationInputTokens, usage.CacheReadInputTokens
	clamped := false
	clampField := func(v *int) {
		if *v < 0 {
			*v = 0
			clamped = true
		} else if *v > maxSystemOneStorageTokensPerField {
			*v = maxSystemOneStorageTokensPerField
			clamped = true
		}
	}
	clampField(&usage.InputTokens)
	clampField(&usage.OutputTokens)
	clampField(&usage.CacheCreationInputTokens)
	clampField(&usage.CacheReadInputTokens)
	if !clamped {
		return
	}
	var accountID int64
	if account != nil {
		accountID = account.ID
	}
	logger.L().Warn("systemone.usage_tokens_clamped_for_int32_storage",
		zap.Int64("account_id", accountID),
		zap.String("request_id", requestID),
		zap.Int("raw_input_tokens", rawIn),
		zap.Int("raw_output_tokens", rawOut),
		zap.Int("raw_cache_creation_tokens", rawCacheCreate),
		zap.Int("raw_cache_read_tokens", rawCacheRead),
		zap.Int("clamped_input_tokens", usage.InputTokens),
		zap.Int("clamped_output_tokens", usage.OutputTokens),
		zap.Int("clamped_cache_creation_tokens", usage.CacheCreationInputTokens),
		zap.Int("clamped_cache_read_tokens", usage.CacheReadInputTokens),
		zap.Int("storage_field_max", maxSystemOneStorageTokensPerField),
	)
}
