package service

import (
	"context"
	"fmt"
	"net/http"
	"time"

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
	return time.Duration(seconds) * time.Second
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
