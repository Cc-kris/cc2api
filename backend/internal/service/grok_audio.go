package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// DefaultGrokRealtimeDialTimeout bounds the pre-accept upstream handshake.
// The timeout only covers dialing; an established session is not interrupted.
const DefaultGrokRealtimeDialTimeout = 12 * time.Second

// DefaultGrokRealtimeWSReadLimitBytes caps individual client Realtime WebSocket
// messages so base64 audio frames are not truncated at coder/websocket's 32KB
// default while keeping memory bounded.
const DefaultGrokRealtimeWSReadLimitBytes int64 = openAIWSMessageReadLimitBytes

// ErrInvalidGrokVoiceEndpoint indicates a malformed or unsupported voice path.
var ErrInvalidGrokVoiceEndpoint = errors.New("invalid grok voice endpoint")

// supportedGrokVoiceHTTPEndpoints are xAI Voice HTTP paths we forward as-is.
var supportedGrokVoiceHTTPEndpoints = map[string]struct{}{
	"tts":           {},
	"stt":           {},
	"custom-voices": {},
}

// ForwardGrokVoice forwards the official xAI Voice HTTP APIs (/tts, /stt, and
// the custom-voices CRUD/audio subresources).
// The response is intentionally passed through because TTS returns audio bytes
// while STT returns JSON and xAI may add format-specific headers.
// Voice forwarding intentionally does NOT use HTTPUpstreamProfileGrok.
func (s *OpenAIGatewayService) ForwardGrokVoice(ctx context.Context, c *gin.Context, account *Account, endpoint string, body []byte, contentType string) (*OpenAIForwardResult, error) {
	if s == nil || account == nil {
		return nil, fmt.Errorf("grok voice service/account is required")
	}
	if account.Platform != PlatformGrok {
		return nil, fmt.Errorf("account platform %s is not supported for grok voice", account.Platform)
	}
	endpoint = strings.Trim(strings.TrimSpace(endpoint), "/")
	parts := strings.Split(endpoint, "/")
	baseEndpoint := parts[0]
	if _, ok := supportedGrokVoiceHTTPEndpoints[baseEndpoint]; !ok {
		return nil, fmt.Errorf("%w: unsupported grok voice endpoint: %s", ErrInvalidGrokVoiceEndpoint, endpoint)
	}
	if len(parts) > 1 && baseEndpoint != "custom-voices" {
		return nil, fmt.Errorf("%w: unsupported grok voice endpoint: %s", ErrInvalidGrokVoiceEndpoint, endpoint)
	}
	if baseEndpoint == "custom-voices" {
		if len(parts) > 3 || (len(parts) == 3 && parts[2] != "audio") {
			return nil, fmt.Errorf("%w: unsupported grok voice endpoint: %s", ErrInvalidGrokVoiceEndpoint, endpoint)
		}
	}
	for _, part := range parts[1:] {
		if part == "" || part == "." || part == ".." || strings.ContainsAny(part, "?#\\") {
			return nil, fmt.Errorf("%w: invalid grok voice endpoint path", ErrInvalidGrokVoiceEndpoint)
		}
	}
	token, _, err := s.getRequestCredential(ctx, c, account)
	if err != nil {
		return nil, err
	}
	targetURL, err := buildGrokVoiceURL(account, s.cfg, endpoint)
	if err != nil {
		return nil, err
	}
	upstreamCtx, release := detachUpstreamContext(ctx)
	defer release()
	method := http.MethodPost
	if c != nil && c.Request != nil && strings.TrimSpace(c.Request.Method) != "" {
		method = c.Request.Method
	}
	// GET/DELETE without a payload must not send an empty object body.
	var reqBody io.Reader
	if len(body) > 0 {
		reqBody = bytes.NewReader(body)
	} else if method != http.MethodGet && method != http.MethodDelete {
		reqBody = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(WithHTTPUpstreamRedirectsDisabled(upstreamCtx), method, targetURL, reqBody)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json, audio/*")
	trimmedContentType := strings.TrimSpace(contentType)
	if trimmedContentType != "" {
		req.Header.Set("Content-Type", trimmedContentType)
	} else if len(body) > 0 || (method != http.MethodGet && method != http.MethodDelete) {
		req.Header.Set("Content-Type", "application/json")
	}
	// Match media path: CLI identity headers only on the CLI chat proxy.
	// Official api.x.ai voice rejects or mistreats OAuth when CLI headers are stamped.
	if account.IsGrokOAuth() && isGrokCLIProxyTarget(targetURL) {
		applyGrokCLIHeaders(req.Header)
	}
	account.ApplyHeaderOverrides(req.Header)

	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	started := time.Now()
	resp, err := s.httpUpstream.Do(req, proxyURL, account.ID, account.Concurrency)
	SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, time.Since(started).Milliseconds())
	if err != nil {
		return nil, s.handleOpenAIUpstreamTransportError(ctx, c, account, err, false)
	}
	defer func() { _ = resp.Body.Close() }()
	requestIDHeader := firstNonEmpty(resp.Header.Get("x-request-id"), resp.Header.Get("xai-request-id"))
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		safeMsg := fmt.Sprintf("grok voice upstream status %d (redirect_blocked)", resp.StatusCode)
		setOpsUpstreamError(c, resp.StatusCode, safeMsg, "")
		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			ProxyID:            opsUpstreamProxyID(account),
			ProxyName:          opsUpstreamProxyName(account),
			Platform:           account.Platform,
			AccountID:          account.ID,
			AccountName:        account.Name,
			UpstreamStatusCode: resp.StatusCode,
			UpstreamRequestID:  requestIDHeader,
			Kind:               "http_error",
			Message:            safeMsg,
		})
		return nil, fmt.Errorf("grok voice upstream redirect is not allowed (status=%d)", resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		return s.handleGrokVoiceErrorResponse(ctx, resp, c, account, requestIDHeader, baseEndpoint)
	}
	data, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
	if err != nil {
		return nil, err
	}
	writeGrokMediaResponse(c, resp, data, s.responseHeaderFilter)
	audioUsage := estimateGrokVoiceAudioUsage(baseEndpoint, body, contentType, data, time.Since(started))
	upstreamID := firstNonEmpty(resp.Header.Get("x-request-id"), resp.Header.Get("xai-request-id"))
	billingRequestID := StableGrokAudioBillingRequestID(upstreamID)
	return &OpenAIForwardResult{
		// Forced durable money-event id so usage_billing_dedup cannot collapse under a reused client id.
		RequestID:              billingRequestID,
		ForcedBillingRequestID: billingRequestID,
		UpstreamHeaders:        resp.Header.Clone(),
		Model:                  baseEndpoint,
		UpstreamModel:          baseEndpoint,
		Duration:               time.Since(started),
		AudioUsage:             audioUsage,
	}, nil
}

// handleGrokVoiceErrorResponse classifies upstream Voice HTTP errors while
// strictly excluding raw upstream error bodies (which may echo spoken TTS text)
// from Ops error logs and diagnostics.
func (s *OpenAIGatewayService) handleGrokVoiceErrorResponse(
	ctx context.Context,
	resp *http.Response,
	c *gin.Context,
	account *Account,
	requestIDHeader string,
	baseEndpoint string,
) (*OpenAIForwardResult, error) {
	body := s.readUpstreamErrorBody(resp)
	retryHere := isGrokMediaRequestPressure(resp.StatusCode, body)
	category := grokVoiceUpstreamErrorCategory(resp.StatusCode, retryHere, body)
	safeMsg := fmt.Sprintf("grok voice upstream status %d (%s)", resp.StatusCode, category)
	if !retryHere {
		// Override persisted/cached temp-unsched diagnostic text so raw Voice
		// upstream bodies (which may echo spoken TTS text) are only matched in
		// memory and never written to account DB state or Redis cache.
		policyCtx := context.WithValue(ctx, upstreamErrorDiagnosticMessageKey{}, safeMsg)
		s.handleGrokAccountUpstreamError(policyCtx, account, resp.StatusCode, resp.Header, body)
	}

	// Never record upstream error body or extracted error message text into Ops
	// detail/message: upstream error responses can reflect spoken TTS text.
	setOpsUpstreamError(c, resp.StatusCode, safeMsg, "")

	if isGrokContentPolicyRejection(resp.StatusCode, body) {
		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			ProxyID:            opsUpstreamProxyID(account),
			ProxyName:          opsUpstreamProxyName(account),
			Platform:           account.Platform,
			AccountID:          account.ID,
			AccountName:        account.Name,
			UpstreamStatusCode: resp.StatusCode,
			UpstreamRequestID:  requestIDHeader,
			Kind:               "http_error",
			Message:            safeMsg,
		})
		MarkResponseCommitted(c)
		writeGrokMediaErrorResponse(c, http.StatusForbidden, "invalid_request_error", "Request rejected by content policy")
		return nil, fmt.Errorf("grok voice content policy rejection (status=%d)", resp.StatusCode)
	}

	if status, errType, errMsg, matched := applyErrorPassthroughRule(
		c,
		account.Platform,
		resp.StatusCode,
		body,
		http.StatusBadGateway,
		"upstream_error",
		"Upstream request failed",
	); matched {
		MarkResponseCommitted(c)
		writeGrokMediaErrorResponse(c, status, errType, errMsg)
		return nil, fmt.Errorf("grok voice upstream error: %d (passthrough rule matched)", resp.StatusCode)
	}

	if !account.ShouldHandleErrorCode(resp.StatusCode) {
		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			ProxyID:            opsUpstreamProxyID(account),
			ProxyName:          opsUpstreamProxyName(account),
			Platform:           account.Platform,
			AccountID:          account.ID,
			AccountName:        account.Name,
			UpstreamStatusCode: resp.StatusCode,
			UpstreamRequestID:  requestIDHeader,
			Kind:               "http_error",
			Message:            safeMsg,
		})
		MarkResponseCommitted(c)
		writeGrokMediaErrorResponse(c, http.StatusInternalServerError, "upstream_error", "Upstream gateway error")
		return nil, fmt.Errorf("grok voice upstream error: %d (not in custom error codes)", resp.StatusCode)
	}

	kind := "http_error"
	if s.shouldFailoverGrokUpstreamError(ctx, resp.StatusCode, body) {
		kind = "failover"
	}
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		ProxyID:            opsUpstreamProxyID(account),
		ProxyName:          opsUpstreamProxyName(account),
		Platform:           account.Platform,
		AccountID:          account.ID,
		AccountName:        account.Name,
		UpstreamStatusCode: resp.StatusCode,
		UpstreamRequestID:  requestIDHeader,
		Kind:               kind,
		Message:            safeMsg,
	})
	if kind == "failover" && retryHere {
		return nil, &UpstreamFailoverError{
			StatusCode:             resp.StatusCode,
			ResponseHeaders:        resp.Header.Clone(),
			RetryableOnSameAccount: true,
			Scope:                  GatewayFailureScopeRequest,
			Reason:                 GatewayFailureReasonGrokMediaPressure,
			NextAccountAction:      NextAccountStop,
		}
	}
	if kind == "failover" {
		return nil, &UpstreamFailoverError{
			StatusCode:             resp.StatusCode,
			ResponseHeaders:        resp.Header.Clone(),
			RetryableOnSameAccount: account.IsPoolMode() && account.IsPoolModeRetryableStatus(resp.StatusCode),
		}
	}

	MarkResponseCommitted(c)
	writeGrokMediaErrorResponse(c, resp.StatusCode, grokMediaErrorType(resp.StatusCode), fmt.Sprintf("Voice upstream returned status %d", resp.StatusCode))
	return nil, fmt.Errorf("grok voice upstream error (%s): status=%d", baseEndpoint, resp.StatusCode)
}

func grokVoiceUpstreamErrorCategory(statusCode int, pressure bool, body []byte) string {
	switch {
	case isGrokContentPolicyRejection(statusCode, body):
		return "content_policy"
	case pressure:
		return "capacity_pressure"
	case statusCode == http.StatusTooManyRequests:
		return "rate_limited"
	case statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden:
		return "auth_error"
	case statusCode >= 500:
		return "upstream_5xx"
	default:
		return "upstream_4xx"
	}
}

// SelectGrokRealtimeCandidate selects the single next eligible Grok candidate
// for Realtime pre-accept without internally sweeping past slot-busy accounts,
// so the caller enforces one unified 4-candidate attempt budget across slot,
// credential, and handshake failures and distinguishes zero eligible candidates
// (503) from all-attempted candidates failing (502).
func (s *OpenAIGatewayService) SelectGrokRealtimeCandidate(
	ctx context.Context,
	groupID *int64,
	excludedIDs map[int64]struct{},
) (*AccountSelectionResult, error) {
	if s == nil || (s.schedulerSnapshot == nil && s.accountRepo == nil) {
		return nil, ErrNoAvailableAccounts
	}
	candidates, _, err := s.listEligibleCompatiblePlatformCandidates(
		ctx, groupID, "", "", excludedIDs, OpenAIEndpointCapabilityChatCompletions, PlatformGrok,
	)
	if err != nil {
		return nil, err
	}
	account := candidates[0]
	if s.concurrencyService == nil || s.concurrencyService.cache == nil || account.Concurrency <= 0 {
		return s.newSelectionResult(ctx, account, true, nil, nil)
	}
	// Realtime pre-accept uses non-blocking single-try slot acquisition so a
	// busy candidate never sits in a 30s wait queue consuming the 12s dial
	// budget before idle candidates can be attempted.
	waitPlan := &AccountWaitPlan{
		AccountID:      account.ID,
		MaxConcurrency: account.Concurrency,
		Timeout:        0,
		MaxWaiting:     0,
	}
	return s.newSelectionResult(ctx, account, false, nil, waitPlan)
}

// ProxyGrokRealtime relays JSON Realtime events to xAI's native Voice WS.
// Audio is carried as base64 inside JSON events, so preserving the JSON bytes
// is sufficient and avoids translating protocol event types.
func (s *OpenAIGatewayService) ProxyGrokRealtime(ctx context.Context, c *gin.Context, client *coderws.Conn, account *Account, token, model string) (bool, error) {
	if s == nil || client == nil || account == nil {
		return false, fmt.Errorf("realtime service, client, and account are required")
	}
	if account.Platform != PlatformGrok {
		return false, fmt.Errorf("account platform %s is not supported for grok realtime", account.Platform)
	}
	upstream, err := s.OpenGrokRealtime(ctx, account, token, model)
	if err != nil {
		return false, err
	}
	defer func() { _ = upstream.Close() }()
	return s.ProxyGrokRealtimeConn(ctx, c, client, upstream)
}

type GrokRealtimeUpstream struct{ conn openAIWSClientConn }

// GrokRealtimeDialError preserves an HTTP status returned before WebSocket
// upgrade so handlers can apply the normal Grok account policy.
type GrokRealtimeDialError struct {
	StatusCode int
	Err        error
}

func (e *GrokRealtimeDialError) Error() string { return e.Err.Error() }
func (e *GrokRealtimeDialError) Unwrap() error { return e.Err }

func (u *GrokRealtimeUpstream) Close() error {
	if u == nil || u.conn == nil {
		return nil
	}
	return u.conn.Close()
}

func (s *OpenAIGatewayService) OpenGrokRealtime(ctx context.Context, account *Account, token, model string, extraQuery ...url.Values) (*GrokRealtimeUpstream, error) {
	if s == nil || account == nil || account.Platform != PlatformGrok {
		return nil, fmt.Errorf("grok realtime account is required")
	}
	base, err := buildGrokVoiceURL(account, s.cfg, "realtime")
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	u.Scheme = "wss"
	q := u.Query()
	for _, extra := range extraQuery {
		for k, vals := range extra {
			if strings.EqualFold(k, "model") {
				continue
			}
			q[k] = append([]string(nil), vals...)
		}
	}
	q.Set("model", firstNonEmpty(model, "grok-voice-latest"))
	u.RawQuery = q.Encode()
	headers := http.Header{"Authorization": []string{"Bearer " + token}}
	if account.IsGrokOAuth() && isGrokCLIProxyTarget(u.String()) {
		applyGrokCLIHeaders(headers)
	}
	account.ApplyHeaderOverrides(headers)
	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	conn, status, _, err := s.getOpenAIWSPassthroughDialer().Dial(WithHTTPUpstreamRedirectsDisabled(ctx), u.String(), headers, proxyURL)
	if err != nil {
		if status <= 0 {
			var wsDialErr *openAIWSDialError
			if errors.As(err, &wsDialErr) && wsDialErr.StatusCode > 0 {
				status = wsDialErr.StatusCode
			}
		}
		return nil, &GrokRealtimeDialError{StatusCode: status, Err: err}
	}
	return &GrokRealtimeUpstream{conn: conn}, nil
}

// HandleGrokRealtimeUpstreamError applies the shared Grok account policy to a
// failed pre-accept WebSocket handshake.
func (s *OpenAIGatewayService) HandleGrokRealtimeUpstreamError(ctx context.Context, account *Account, statusCode int, body []byte) {
	if statusCode <= 0 {
		statusCode = http.StatusBadGateway
	}
	s.handleGrokAccountUpstreamError(ctx, account, statusCode, nil, body)
}

func (s *OpenAIGatewayService) ProxyGrokRealtimeConn(ctx context.Context, c *gin.Context, client *coderws.Conn, upstream *GrokRealtimeUpstream) (bool, error) {
	if s == nil || client == nil || upstream == nil || upstream.conn == nil {
		return false, fmt.Errorf("realtime connection is required")
	}
	conn := upstream.conn

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errCh := make(chan error, 2)
	var wg sync.WaitGroup
	var audioObserved atomic.Bool

	wg.Add(2)
	// Upstream → client
	go func() {
		defer wg.Done()
		for {
			msg, readErr := conn.ReadMessage(ctx)
			if readErr != nil {
				errCh <- readErr
				return
			}
			if grokRealtimeEventHasAudio(msg) {
				audioObserved.Store(true)
			}
			if writeErr := client.Write(ctx, coderws.MessageText, msg); writeErr != nil {
				errCh <- writeErr
				return
			}
		}
	}()

	// Client → upstream (JSON events only)
	go func() {
		defer wg.Done()
		for {
			kind, msg, readErr := client.Read(ctx)
			if readErr != nil {
				errCh <- readErr
				return
			}
			if kind != coderws.MessageText && kind != coderws.MessageBinary {
				continue
			}
			if grokRealtimeEventHasAudio(msg) {
				audioObserved.Store(true)
			}
			var raw json.RawMessage
			if unmarshalErr := json.Unmarshal(msg, &raw); unmarshalErr != nil {
				errCh <- fmt.Errorf("invalid realtime event: %w", unmarshalErr)
				return
			}
			if writeErr := conn.WriteJSON(ctx, raw); writeErr != nil {
				errCh <- writeErr
				return
			}
		}
	}()

	return awaitGrokRealtimeAudioObserved(errCh, cancel, func() { _ = conn.Close() }, &wg, &audioObserved)
}

// ProbeGrokRealtime performs the upstream WebSocket handshake without sending
// any client-visible events. Handlers use it before accepting the downstream
// upgrade so authentication and endpoint failures remain ordinary HTTP errors.
func (s *OpenAIGatewayService) ProbeGrokRealtime(ctx context.Context, account *Account, token, model string, extraQuery ...url.Values) error {
	upstream, err := s.OpenGrokRealtime(ctx, account, token, model, extraQuery...)
	if err != nil {
		return err
	}
	return upstream.Close()
}

// awaitGrokRealtimeAudioObserved MUST receive the first termination signal,
// cancel/unblock the opposite relay direction, wait for BOTH relay goroutines
// to exit, and ONLY THEN load audioObserved so concurrent audio frames cannot
// be missed on simultaneous shutdown.
func awaitGrokRealtimeAudioObserved(
	errCh <-chan error,
	cancel context.CancelFunc,
	closeUpstream func(),
	wg *sync.WaitGroup,
	audioObserved *atomic.Bool,
) (bool, error) {
	err := <-errCh
	if cancel != nil {
		cancel()
	}
	if closeUpstream != nil {
		closeUpstream()
	}
	if wg != nil {
		wg.Wait()
	}
	if audioObserved == nil {
		return false, err
	}
	return audioObserved.Load(), err
}

func grokRealtimeEventHasAudio(msg []byte) bool {
	if !gjson.ValidBytes(msg) {
		return false
	}
	typeField := gjson.GetBytes(msg, "type")
	if typeField.Type != gjson.String {
		return false
	}
	eventType := strings.ToLower(strings.TrimSpace(typeField.String()))
	if !strings.Contains(eventType, "audio") || strings.Contains(eventType, "transcript") {
		return false
	}
	for _, path := range []string{"audio", "delta", "data"} {
		value := gjson.GetBytes(msg, path)
		if value.Type == gjson.String && strings.TrimSpace(value.String()) != "" {
			return true
		}
	}
	return false
}

// estimateGrokVoiceAudioUsage derives billing units from the request/response.
// TTS: million characters of input text; STT: hours approximated from request body size
// when duration is unknown; custom-voices: no units (nil).
func estimateGrokVoiceAudioUsage(endpoint string, reqBody []byte, contentType string, respBody []byte, elapsed time.Duration) *AudioUsage {
	switch strings.TrimSpace(endpoint) {
	case "tts":
		// Prefer JSON "input" / "text" fields; fallback to raw body length.
		chars := 0
		if gjson.ValidBytes(reqBody) {
			for _, key := range []string{"input", "text", "prompt"} {
				if s := strings.TrimSpace(gjson.GetBytes(reqBody, key).String()); s != "" {
					chars = len([]rune(s))
					break
				}
			}
		}
		if chars <= 0 {
			chars = len(reqBody)
		}
		if chars <= 0 {
			return nil
		}
		return &AudioUsage{Mode: "tts", DurationOrUnits: float64(chars) / 1_000_000.0}
	case "stt":
		// Strictly prioritize trusted upstream duration -> explicit audio/client
		// duration (anti-underbill floored against payload size) -> payload size
		// heuristic. Never fall back to HTTP request wall-clock elapsed time.
		secs := 0.0
		usedClientDuration := false
		if gjson.ValidBytes(respBody) {
			for _, path := range []string{"duration", "duration_seconds", "audio_duration", "usage.seconds"} {
				if v := gjson.GetBytes(respBody, path); v.Exists() && v.Type == gjson.Number {
					f := v.Float()
					if f > 0 && !math.IsNaN(f) && !math.IsInf(f, 0) {
						secs = f
						break
					}
				}
			}
		}
		// Multipart / body size heuristic: ~16KB/s for compressed speech (lower bound).
		sizeFloor := 0.0
		if len(reqBody) > 0 {
			sizeFloor = float64(len(reqBody)) / 16000.0
		}
		if secs <= 0 && gjson.ValidBytes(reqBody) {
			for _, path := range []string{"duration_seconds", "audio_duration", "duration"} {
				if v := gjson.GetBytes(reqBody, path); v.Exists() && v.Type == gjson.Number {
					f := v.Float()
					if f > 0 && !math.IsNaN(f) && !math.IsInf(f, 0) {
						secs = f
						usedClientDuration = true
						break
					}
				}
			}
		}
		if usedClientDuration && sizeFloor > 0 && secs < sizeFloor {
			secs = sizeFloor
		}
		if secs <= 0 {
			secs = sizeFloor
		}
		if secs <= 0 {
			return nil
		}
		return &AudioUsage{Mode: "stt", DurationOrUnits: secs / 3600.0}
	case "realtime":
		mins := elapsed.Minutes()
		if mins <= 0 {
			return nil
		}
		return &AudioUsage{Mode: "realtime", DurationOrUnits: mins}
	default:
		return nil
	}
}
