package service

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// defaultGrokStreamIdleTimeout is the Grok-only upstream-read deadline used when
// gateway.stream_data_interval_timeout is unset. A zero global value disables
// the generic watchdog, which would let a hung Grok SSE body pin a request (and
// a concurrency slot) until the client gives up. Long enough for slow thinking
// models, short enough to release a dead socket. V06-AC63.
const defaultGrokStreamIdleTimeout = 180 * time.Second

// resolveGrokStreamIdleTimeout returns the effective upstream-read idle timeout
// for Grok streams: the global gateway setting when positive, otherwise the
// Grok-only default.
func resolveGrokStreamIdleTimeout(configuredSeconds int) time.Duration {
	if configuredSeconds > 0 {
		return time.Duration(configuredSeconds) * time.Second
	}
	return defaultGrokStreamIdleTimeout
}

func (s *OpenAIGatewayService) openAICompatStreamIdleTimeout(account *Account) time.Duration {
	configured := 0
	if s.cfg != nil {
		configured = s.cfg.Gateway.StreamDataIntervalTimeout
	}
	if account.IsGrok() {
		return resolveGrokStreamIdleTimeout(configured)
	}
	if configured > 0 {
		return time.Duration(configured) * time.Second
	}
	return 0
}

// grokPreOutputIdleFailover converts an idle Grok stream into a bounded,
// handler-visible failover. It only applies before any client-visible output:
// after output, switching accounts would replay content the client already saw,
// so the terminal idle contract stays in force. The same-account replay budget
// is closed on purpose — a hung stream must cost one deadline, not three.
func (s *OpenAIGatewayService) grokPreOutputIdleFailover(
	c *gin.Context,
	account *Account,
	upstreamRequestID string,
	idle time.Duration,
	clientOutputStarted bool,
) *UpstreamFailoverError {
	if s == nil || account == nil || c == nil || account.Platform != PlatformGrok {
		return nil
	}
	if openAIStreamClientOutputStarted(c, clientOutputStarted) {
		return nil
	}
	message := fmt.Sprintf("Grok stream idle timeout after %s with no upstream data", idle.Round(time.Second))
	failure := s.newOpenAIStreamFailoverError(c, account, false, upstreamRequestID, nil, message)
	failure.StatusCode = http.StatusBadGateway
	failure.Reason = GatewayFailureReasonPreOutput
	failure.RetryableOnSameAccount = true
	failure.RequestScopedTransient = true
	// Fail over on the first deadline instead of replaying a hung stream.
	failure.SameAccountRetryBudgetExhausted = true
	failure.ResponseBody = []byte(`{"error":{"code":"empty_upstream","message":"` + strings.ReplaceAll(message, `"`, `'`) + `"}}`)
	return failure
}
