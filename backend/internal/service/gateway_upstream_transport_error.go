package service

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"syscall"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// gatewayTransportErrorTempUnschedDuration is how long an account is temporarily
// unscheduled after a durable transport failure (matches the OpenAI-side
// openAITransportErrorTempUnschedDuration).
const gatewayTransportErrorTempUnschedDuration = 10 * time.Minute

// gatewayTransportFailoverBody is the Anthropic-format error body attached to
// the failover error for a transport-level failure. Kept identical to the
// legacy inline 502 body so the client-visible payload is unchanged if
// failover is ultimately exhausted.
var gatewayTransportFailoverBody = []byte(`{"type":"error","error":{"type":"upstream_error","message":"Upstream request failed"}}`)

// upstreamTransportErrorClass describes how to react to a transport-level upstream
// failure — i.e. the HTTP round-trip never completed (proxy / DNS / TCP / TLS
// error, no HTTP status code received).
type upstreamTransportErrorClass struct {
	// Persistent marks failures where retrying the same proxy/account is
	// pointless: expired or rejected proxy credentials, a dead proxy endpoint,
	// or DNS/routing failure. Such accounts should be temporarily unscheduled
	// instead of being repeatedly scheduled into hard failures.
	Persistent bool
}

// persistentUpstreamTransportErrorMarkers are substrings (matched case-insensitively
// against the raw transport error) that indicate a durable proxy/network fault.
// Matched signals are intentionally specific failure reasons rather than the
// operation name so transient timeouts are not misclassified as durable.
var persistentUpstreamTransportErrorMarkers = []string{
	"authentication failed",         // SOCKS5 RFC1929 / proxy credentials rejected
	"proxy authentication required", // HTTP proxy 407
	"connection refused",            // proxy/upstream endpoint down
	"no route to host",
	"network is unreachable",
	"no such host", // DNS resolution failure (bad/expired proxy hostname)
}

// classifyUpstreamTransportError decides whether a transport-level upstream error
// is durable (Persistent — evict the account) or transient (fail over to a healthy
// account while keeping this one schedulable). Shared across Gemini and future
// Anthropic/Bedrock transport error handling.
func classifyUpstreamTransportError(err error) upstreamTransportErrorClass {
	if err == nil {
		return upstreamTransportErrorClass{}
	}

	if errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.EHOSTUNREACH) ||
		errors.Is(err, syscall.ENETUNREACH) {
		return upstreamTransportErrorClass{Persistent: true}
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
		return upstreamTransportErrorClass{Persistent: true}
	}

	msg := strings.ToLower(err.Error())
	for _, marker := range persistentUpstreamTransportErrorMarkers {
		if strings.Contains(msg, marker) {
			return upstreamTransportErrorClass{Persistent: true}
		}
	}
	return upstreamTransportErrorClass{}
}

// isClientCanceledTransportError reports whether a transport-level failure was
// caused by the client disconnecting: the request context itself is canceled
// and the round-trip aborted with context.Canceled. Such a failure says nothing
// about the upstream, so it is not recorded as an Ops upstream error event.
func isClientCanceledTransportError(ctx context.Context, err error) bool {
	return errors.Is(err, context.Canceled) && ctx != nil && errors.Is(ctx.Err(), context.Canceled)
}

// tempUnscheduleAccountForTransportError is the repo-level implementation
// shared by every forward path whose scheduler reads the persisted
// temp-unschedulable state (Anthropic/Bedrock and Gemini).
//
// Log semantics:
//   - "gateway.account_temp_unscheduled_transport" — DB write succeeded.
//   - "gateway.account_temp_unschedule_transport_failed" — DB write attempted
//     but returned an error (the account remains schedulable).
func tempUnscheduleAccountForTransportError(ctx context.Context, repo AccountRepository, account *Account, safeErr string) {
	if account == nil || repo == nil {
		return
	}
	until := time.Now().Add(gatewayTransportErrorTempUnschedDuration)
	reason := "upstream transport error (proxy/network): " + safeErr

	bgCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), openAIAccountStateUpdateTimeout)
	defer cancel()
	if err := repo.SetTempUnschedulable(bgCtx, account.ID, until, reason); err != nil {
		logger.L().With(zap.String("component", "service.gateway")).Warn(
			"gateway.account_temp_unschedule_transport_failed",
			zap.Int64("account_id", account.ID),
			zap.Error(err),
		)
		return
	}
	logger.L().With(zap.String("component", "service.gateway")).Warn(
		"gateway.account_temp_unscheduled_transport",
		zap.Int64("account_id", account.ID),
		zap.String("account_name", account.Name),
		zap.String("platform", account.Platform),
		zap.Time("until", until),
		zap.String("reason", reason),
	)
}

// isGatewayRequestCanceled reports whether the transport failure occurred on a
// client-canceled request (either err wraps context.Canceled or the request
// context itself has already been canceled).
func isGatewayRequestCanceled(ctx context.Context, c *gin.Context, err error) bool {
	return isClientCanceledTransportError(ctx, err) ||
		errors.Is(err, context.Canceled) ||
		(ctx != nil && errors.Is(ctx.Err(), context.Canceled)) ||
		(c != nil && c.Request != nil && errors.Is(c.Request.Context().Err(), context.Canceled))
}

// handleUpstreamTransportError handles a transport-level upstream failure on
// the Anthropic/Bedrock/compat forward paths (Do/DoWithTLS returned a non-HTTP
// error: proxy / DNS / TCP / TLS). It:
//  1. short-circuits client cancellation (context.Canceled) before Ops
//     recording, failover, or eviction — the upstream never had a chance to
//     exhibit a fault;
//  2. records the failure in Ops error logs (status 0, kind=request_error),
//     preserving caller-supplied path fields (UpstreamURL, Passthrough) and
//     attaching account identity and proxy attribution;
//  3. returns the original error without failover or eviction if the caller's
//     own deadline expired, while treating an upstream-side DeadlineExceeded on
//     a live request as a transient failover;
//  4. for durable faults (expired/rejected proxy creds, dead proxy,
//     DNS/routing) temporarily unschedules the account for 10 minutes via
//     tempUnscheduleAccountForTransportError (independent of OpenAI's
//     V12-R03 disable_openai_transport_error_cooldown toggle);
//  5. returns *UpstreamFailoverError (502) with SameAccountRetryBudgetExhausted
//     so failover switches accounts immediately without same-account retry
//     (even when failover_on_any_error is enabled), and without writing to the
//     response so the handler owns failover or protocol-correct error rendering.
func (s *GatewayService) handleUpstreamTransportError(ctx context.Context, c *gin.Context, account *Account, err error, event OpsUpstreamErrorEvent) error {
	if isGatewayRequestCanceled(ctx, c, err) {
		return err
	}

	safeErr := sanitizeUpstreamErrorMessage(err.Error())
	setOpsUpstreamError(c, 0, safeErr, "")
	if account != nil {
		event.Platform = account.Platform
		event.AccountID = account.ID
		event.AccountName = account.Name
		event.ProxyID, event.ProxyName = opsUpstreamProxyAttribution(account)
	}
	event.UpstreamStatusCode = 0
	event.Kind = "request_error"
	event.Message = safeErr
	appendOpsUpstreamError(c, event)

	if errors.Is(err, context.DeadlineExceeded) &&
		((ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)) ||
			(c != nil && c.Request != nil && errors.Is(c.Request.Context().Err(), context.DeadlineExceeded))) {
		return err
	}

	if s != nil && ctx != nil {
		s.rateLimitService.noteOllamaCloudUsageTransportError(ctx, account, err)
	}

	if classifyUpstreamTransportError(err).Persistent && s != nil {
		tempUnscheduleAccountForTransportError(ctx, s.accountRepo, account, safeErr)
	}

	return &UpstreamFailoverError{
		StatusCode:                      http.StatusBadGateway,
		ResponseBody:                    gatewayTransportFailoverBody,
		SameAccountRetryBudgetExhausted: true,
	}
}

// handleInternalRetryTransportError handles transport errors from Forward's
// internal business-fallback retries (thinking signature downgrade, tool
// signature downgrade, and budget rectifier).
//
// Returns canceled=true when the client canceled the request (no Ops event and
// no account eviction; caller should stop and return err instead of rendering a
// stale 400). Otherwise records the Ops error event and applies the shared
// persistent transport classifier to evict broken proxies/endpoints, while
// preserving the caller's fallback to the original 400 response.
func (s *GatewayService) handleInternalRetryTransportError(ctx context.Context, c *gin.Context, account *Account, err error, event OpsUpstreamErrorEvent) (canceled bool) {
	if isGatewayRequestCanceled(ctx, c, err) {
		return true
	}

	safeErr := sanitizeUpstreamErrorMessage(err.Error())
	if account != nil {
		event.Platform = account.Platform
		event.AccountID = account.ID
		event.AccountName = account.Name
		event.ProxyID, event.ProxyName = opsUpstreamProxyAttribution(account)
	}
	event.UpstreamStatusCode = 0
	if event.Kind == "" {
		event.Kind = "request_error"
	}
	event.Message = safeErr
	appendOpsUpstreamError(c, event)

	if errors.Is(err, context.DeadlineExceeded) &&
		((ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)) ||
			(c != nil && c.Request != nil && errors.Is(c.Request.Context().Err(), context.DeadlineExceeded))) {
		return false
	}

	if s != nil && ctx != nil {
		s.rateLimitService.noteOllamaCloudUsageTransportError(ctx, account, err)
	}

	if classifyUpstreamTransportError(err).Persistent && s != nil {
		tempUnscheduleAccountForTransportError(ctx, s.accountRepo, account, safeErr)
	}

	return false
}
