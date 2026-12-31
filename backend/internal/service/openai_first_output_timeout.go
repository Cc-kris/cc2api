package service

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
)

type openAIHighEffortContextKey struct{}

func prefixHeartbeat(c *gin.Context, anthropic bool) func() error {
	if c == nil || c.Writer == nil {
		return nil
	}
	return func() error {
		c.Header("Content-Type", "text/event-stream")
		c.Header("Cache-Control", "no-cache")
		c.Header("X-Accel-Buffering", "no")
		heartbeat := ":\n\n"
		if anthropic {
			heartbeat = "event: ping\ndata: {\"type\": \"ping\"}\n\n"
		}
		_, err := fmt.Fprint(c.Writer, heartbeat)
		if err == nil {
			c.Writer.Flush()
		}
		return err
	}
}

func (s *OpenAIGatewayService) openAIFirstOutputTimeout(ctx context.Context) time.Duration {
	if s == nil || s.cfg == nil {
		return 0
	}
	seconds := s.cfg.Gateway.OpenAIFirstOutputTimeoutSeconds
	if high, _ := ctx.Value(openAIHighEffortContextKey{}).(bool); high && s.cfg.Gateway.OpenAIHighEffortFirstOutputTimeoutSeconds > 0 {
		seconds = s.cfg.Gateway.OpenAIHighEffortFirstOutputTimeoutSeconds
	}
	if seconds <= 0 {
		return 0
	}
	return time.Duration(seconds) * time.Second
}
func (s *OpenAIGatewayService) openAIFirstOutputTimeoutForEffort(reasoningEffort string) time.Duration {
	if s == nil || s.cfg == nil {
		return 0
	}
	seconds := s.cfg.Gateway.OpenAIFirstOutputTimeoutSeconds
	switch strings.ToLower(strings.TrimSpace(reasoningEffort)) {
	case "high", "xhigh", "max":
		if override := s.cfg.Gateway.OpenAIHighEffortFirstOutputTimeoutSeconds; override > 0 {
			seconds = override
		}
	}
	if seconds <= 0 {
		return 0
	}
	return time.Duration(seconds) * time.Second
}

func (s *OpenAIGatewayService) newOpenAIFirstOutputTimeoutError(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	startTime time.Time,
	originalModel string,
	reasoningEffort string,
	timeout time.Duration,
	phase string,
	responseHeaders http.Header,
) *UpstreamFailoverError {
	elapsed := time.Since(startTime)
	logger.LegacyPrintf(
		"service.openai_gateway",
		"OpenAI first output timeout: account=%d model=%s effort=%s phase=%s elapsed=%s limit=%s",
		account.ID, originalModel, reasoningEffort, phase, elapsed, timeout,
	)
	requestID := ""
	if responseHeaders != nil {
		requestID = strings.TrimSpace(responseHeaders.Get("x-request-id"))
	}
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		Platform: account.Platform, AccountID: account.ID, AccountName: account.Name,
		UpstreamStatusCode: http.StatusGatewayTimeout, UpstreamRequestID: requestID,
		Kind: "first_output_timeout", Message: "OpenAI upstream produced no semantic output before the deadline",
		Detail: fmt.Sprintf("phase=%s elapsed_ms=%d timeout_ms=%d", phase, elapsed.Milliseconds(), timeout.Milliseconds()),
	})
	if s.rateLimitService != nil {
		s.rateLimitService.HandleStreamTimeout(ctx, account, originalModel)
	}
	return &UpstreamFailoverError{
		StatusCode:               http.StatusGatewayTimeout,
		ResponseBody:             []byte(`{"error":{"type":"first_output_timeout","message":"Upstream produced no output before the deadline"}}`),
		ResponseHeaders:          cloneHeader(responseHeaders),
		SafeToFailoverAfterWrite: true,
	}
}
func (s *OpenAIGatewayService) guardResponsesFirstOutput(ctx context.Context, resp *http.Response, c *gin.Context, account *Account, passthrough bool, canonicalModel ...string) error {
	var idle time.Duration
	if s.cfg != nil {
		idle = time.Duration(s.cfg.Gateway.StreamDataIntervalTimeout) * time.Second
	}
	// Grok keeps a bounded pre-output watchdog even when the global interval is
	// unset, so a hung upstream is released instead of pinning the request
	// forever (V06-AC63).
	if account != nil && account.Platform == PlatformGrok {
		configured := 0
		if s.cfg != nil {
			configured = s.cfg.Gateway.StreamDataIntervalTimeout
		}
		idle = resolveGrokStreamIdleTimeout(configured)
	}
	var keepalive time.Duration
	if s.cfg != nil {
		keepalive = time.Duration(s.cfg.Gateway.StreamKeepaliveInterval) * time.Second
	}
	// Keep the original bytes if a heartbeat already committed the writer.
	r := guardStreamFirstOutputWithFailureReplay(ctx, resp, s.openAIFirstOutputTimeout(ctx), false, idle, keepalive, prefixHeartbeat(c, false),
		func(event string, payload []byte) bool {
			return event == "response.failed" && isOpenAIStreamAccountAccessState(account, payload)
		})
	if r.status == 0 {
		if r.event == "response.failed" && !openAIUnarySSEAlreadyCommitted(c) {
			requestID := resp.Header.Get("x-request-id")
			if err := writeOpenAIResponseFailedRule(c, account, passthrough, requestID, r.payload, writeChatCompletionsError); err != nil {
				return err
			}
			return s.newOpenAIAccountAccessStateFailover(ctx, c, account, http.StatusForbidden, requestID, passthrough)
		}
		return r.err
	}
	if r.event == "response.failed" {
		if err := writeOpenAIResponseFailedRule(c, account, passthrough, resp.Header.Get("x-request-id"), r.payload, writeChatCompletionsError); err != nil {
			return err
		}
	}
	message := extractOpenAISSEErrorMessage(r.payload)
	if message == "" {
		message = r.reason
	}
	model := firstRequestedModel(canonicalModel)
	failure := s.newOpenAIStreamFailoverErrorWithModel(c, account, passthrough, resp.Header.Get("x-request-id"), r.payload, message, model, resp.Header)
	failure.StatusCode = r.status
	failure.Reason = GatewayFailureReasonPreOutput
	failure.ResponseHeaders = resp.Header.Clone()
	// Metadata and capacity are not account health failures. Let the common
	// handler own the sole retry budget; don't enter the internal disconnect loop.
	// Preserve explicit model-cooldown denials (!RetryableOnSameAccount) and
	// OAuth 429 bounded retry windows (!SameAccountRetryDeadline.IsZero()).
	if failure.RetryableOnSameAccount && failure.SameAccountRetryDeadline.IsZero() {
		failure.RetryableOnSameAccount = account != nil && account.IsPoolMode() && account.IsPoolModeRetryableStatus(r.status)
	}
	// Keep the canonical error envelope produced above. Replacing it with a
	// response.failed event loses error.type and breaks V02 failover diagnostics.
	return failure
}
func (s *GatewayService) guardAnthropicFirstOutput(ctx context.Context, resp *http.Response, c *gin.Context, account *Account) error {
	var idle time.Duration
	if s.cfg != nil {
		idle = time.Duration(s.cfg.Gateway.StreamDataIntervalTimeout) * time.Second
	}
	var keepalive time.Duration
	if s.cfg != nil {
		keepalive = time.Duration(s.cfg.Gateway.StreamKeepaliveInterval) * time.Second
	}
	r := guardStreamFirstOutputWithKeepalive(ctx, resp, 0, true, idle, keepalive, prefixHeartbeat(c, true))
	if r.reason == "upstream stream data interval timeout before output" {
		return r.err
	}
	if r.status == 0 {
		return r.err
	}
	return &UpstreamFailoverError{StatusCode: r.status, Reason: GatewayFailureReasonPreOutput, ResponseBody: r.payload, ResponseHeaders: resp.Header.Clone(), RetryableOnSameAccount: account != nil && account.IsPoolMode() && account.IsPoolModeRetryableStatus(r.status)}
}
