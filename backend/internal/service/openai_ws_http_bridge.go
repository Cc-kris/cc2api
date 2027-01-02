package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	openAIWSClientReadLimitBytesDefault     int64 = 64 * 1024 * 1024
	openAIWSHTTPBridgeThresholdBytesDefault int64 = 15 * 1024 * 1024
	openAIWSHTTPBridgeErrorBodyLimitBytes         = 64 * 1024
)

const openAIWSHTTPBridgeToolStateContextKey = "openai_ws_http_bridge_tool_state"

type openAIWSHTTPBridgeToolState struct {
	ClientMapping apicompat.ResponsesClientToolMapping
	LoweredTools  json.RawMessage
}

func openAIWSHTTPBridgeToolStateFromContext(c *gin.Context) (openAIWSHTTPBridgeToolState, bool) {
	if c == nil {
		return openAIWSHTTPBridgeToolState{}, false
	}
	value, ok := c.Get(openAIWSHTTPBridgeToolStateContextKey)
	state, typed := value.(openAIWSHTTPBridgeToolState)
	return state, ok && typed
}

func setOpenAIWSHTTPBridgeToolState(c *gin.Context, state openAIWSHTTPBridgeToolState) {
	if c == nil {
		return
	}
	state.LoweredTools = append(json.RawMessage(nil), state.LoweredTools...)
	c.Set(openAIWSHTTPBridgeToolStateContextKey, state)
}

func hasResponsesClientToolMapping(mapping apicompat.ResponsesClientToolMapping) bool {
	return len(mapping.CustomTools) > 0 || mapping.ToolSearch || len(mapping.NamespaceTools) > 0
}

// ResolveOpenAIWSClientFirstMessageTimeout returns the effective client ingress deadline.
func ResolveOpenAIWSClientFirstMessageTimeout(cfg *config.Config) time.Duration {
	seconds := config.DefaultOpenAIWSClientFirstMessageTimeoutSeconds
	if cfg != nil && cfg.Gateway.OpenAIWS.ClientFirstMessageTimeoutSeconds > 0 {
		seconds = cfg.Gateway.OpenAIWS.ClientFirstMessageTimeoutSeconds
	}
	return time.Duration(seconds) * time.Second
}

func ResolveOpenAIWSClientReadLimitBytes(cfg *config.Config) int64 {
	if cfg == nil || cfg.Gateway.OpenAIWS.ClientReadLimitBytes <= 0 {
		return openAIWSClientReadLimitBytesDefault
	}
	return cfg.Gateway.OpenAIWS.ClientReadLimitBytes
}

func (s *OpenAIGatewayService) openAIWSHTTPBridgeEnabled() bool {
	return s != nil && s.cfg != nil && s.cfg.Gateway.OpenAIWS.HTTPBridgeEnabled
}

func (s *OpenAIGatewayService) openAIWSHTTPBridgeThresholdBytes() int64 {
	if s == nil || s.cfg == nil || s.cfg.Gateway.OpenAIWS.HTTPBridgeThresholdBytes <= 0 {
		return openAIWSHTTPBridgeThresholdBytesDefault
	}
	return s.cfg.Gateway.OpenAIWS.HTTPBridgeThresholdBytes
}

func (s *OpenAIGatewayService) shouldBridgeOpenAIWSHTTP(account *Account, payloadBytes int, previousResponseID string) bool {
	if account != nil && account.Platform == PlatformGrok {
		return true
	}
	if !s.openAIWSHTTPBridgeEnabled() {
		return false
	}
	if strings.TrimSpace(previousResponseID) != "" {
		return false
	}
	threshold := s.openAIWSHTTPBridgeThresholdBytes()
	return threshold > 0 && int64(payloadBytes) >= threshold
}

// isOpenAIWSFirstFrameHTTPBridgeSafe strictly checks whether an inbound first
// WebSocket frame is a valid JSON object representing a fresh response.create
// (without previous_response_id, without any duplicate top-level keys, and
// with type omitted/null/blank or "response.create"). Non-create frames,
// malformed JSON, duplicate top-level keys, or continuations must never be
// misrouted onto the HTTP bridge (V12-R87).
func isOpenAIWSFirstFrameHTTPBridgeSafe(payload []byte) bool {
	trimmed := bytes.TrimSpace(payload)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil {
		return false
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return false
	}
	seenKeys := make(map[string]struct{})
	for dec.More() {
		keyTok, keyErr := dec.Token()
		if keyErr != nil {
			return false
		}
		key, ok := keyTok.(string)
		if !ok {
			return false
		}
		if _, dup := seenKeys[key]; dup {
			return false
		}
		seenKeys[key] = struct{}{}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return false
		}
		rawTrimmed := bytes.TrimSpace(raw)
		switch key {
		case "type":
			if bytes.Equal(rawTrimmed, []byte("null")) {
				continue
			}
			var eventType string
			if err := json.Unmarshal(rawTrimmed, &eventType); err != nil {
				return false
			}
			eventType = strings.TrimSpace(eventType)
			if eventType != "" && eventType != "response.create" {
				return false
			}
		case "previous_response_id":
			if bytes.Equal(rawTrimmed, []byte("null")) {
				continue
			}
			var prevID string
			if err := json.Unmarshal(rawTrimmed, &prevID); err != nil {
				return false
			}
			if strings.TrimSpace(prevID) != "" {
				return false
			}
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return false
	}
	endDelim, ok := endTok.(json.Delim)
	if !ok || endDelim != '}' {
		return false
	}
	if _, err := dec.Token(); err != io.EOF {
		return false
	}
	return true
}

func (s *OpenAIGatewayService) shouldBridgeOpenAIWSHTTPFirstFrame(account *Account, rawPayload []byte, effectivePayloadBytes int) bool {
	if account != nil && account.Platform == PlatformGrok {
		return true
	}
	if !s.openAIWSHTTPBridgeEnabled() {
		return false
	}
	threshold := s.openAIWSHTTPBridgeThresholdBytes()
	size := len(rawPayload)
	if effectivePayloadBytes > size {
		size = effectivePayloadBytes
	}
	if threshold <= 0 || int64(size) < threshold {
		return false
	}
	return isOpenAIWSFirstFrameHTTPBridgeSafe(rawPayload)
}

func prepareOpenAIWSHTTPBridgeBody(payload []byte) ([]byte, error) {
	// Bridge framing only changes top-level keys. Keep tool history and other
	// JSON values raw so nested numbers do not pass through float64.
	var body map[string]json.RawMessage
	if err := json.Unmarshal(payload, &body); err != nil {
		return nil, err
	}
	if body == nil {
		return nil, errors.New("response.create payload must be a JSON object")
	}
	delete(body, "type")
	delete(body, "generate")
	delete(body, "previous_response_id")
	body["stream"] = json.RawMessage("true")
	return json.Marshal(body)
}

type openAIWSToolCallReplayCollector struct {
	items    []json.RawMessage
	seen     map[string]struct{}
	allItems []json.RawMessage
	allSeen  map[string]struct{}
}

func (c *openAIWSToolCallReplayCollector) AddEvent(eventType string, message []byte) {
	switch strings.TrimSpace(eventType) {
	case "response.output_item.done":
		item := gjson.GetBytes(message, "item")
		c.addAllItem(item)
		c.addItem(item)
	case "response.completed", "response.done":
		output := gjson.GetBytes(message, "response.output")
		if !output.IsArray() {
			return
		}
		for _, item := range output.Array() {
			c.addAllItem(item)
			c.addItem(item)
		}
	}
}

func (c *openAIWSToolCallReplayCollector) Items() []json.RawMessage {
	if len(c.items) == 0 {
		return nil
	}
	// Copy the slice header while sharing immutable item bodies (V12-R55).
	return append([]json.RawMessage(nil), c.items...)
}

func (c *openAIWSToolCallReplayCollector) AllItems() []json.RawMessage {
	if len(c.allItems) == 0 {
		return nil
	}
	// Copy the slice header while sharing immutable item bodies (V12-R55).
	return append([]json.RawMessage(nil), c.allItems...)
}

func (c *openAIWSToolCallReplayCollector) addAllItem(item gjson.Result) {
	if !item.Exists() || item.Type != gjson.JSON {
		return
	}
	raw := strings.TrimSpace(item.Raw)
	if raw == "" || !strings.HasPrefix(raw, "{") || strings.TrimSpace(item.Get("type").String()) == "" {
		return
	}
	key := strings.TrimSpace(item.Get("id").String())
	if key == "" {
		key = strings.TrimSpace(item.Get("call_id").String())
	}
	if key == "" {
		key = raw
	}
	if c.allSeen == nil {
		c.allSeen = make(map[string]struct{})
	}
	if _, ok := c.allSeen[key]; ok {
		return
	}
	c.allSeen[key] = struct{}{}
	c.allItems = append(c.allItems, json.RawMessage(raw))
}

func (c *openAIWSToolCallReplayCollector) addItem(item gjson.Result) {
	if !item.Exists() || item.Type != gjson.JSON {
		return
	}
	raw := strings.TrimSpace(item.Raw)
	if raw == "" || !strings.HasPrefix(raw, "{") {
		return
	}
	if !isCodexToolCallContextItemType(item.Get("type").String()) {
		return
	}
	key := strings.TrimSpace(item.Get("id").String())
	if key == "" {
		key = strings.TrimSpace(item.Get("call_id").String())
	}
	if key == "" {
		key = raw
	}
	if c.seen == nil {
		c.seen = make(map[string]struct{})
	}
	if _, ok := c.seen[key]; ok {
		return
	}
	c.seen[key] = struct{}{}
	c.items = append(c.items, json.RawMessage(raw))
}

func buildOpenAIWSHTTPBridgeErrorEvent(statusCode int, message string) []byte {
	message = strings.TrimSpace(message)
	if message == "" {
		message = http.StatusText(statusCode)
	}
	if message == "" {
		message = "upstream request failed"
	}
	event := map[string]any{
		"type":            "error",
		"sequence_number": 0,
		"status":          statusCode,
		"error": map[string]any{
			"type":    "upstream_error",
			"message": message,
		},
	}
	body, err := json.Marshal(event)
	if err != nil {
		return []byte(`{"type":"error","sequence_number":0,"error":{"type":"upstream_error","message":"upstream request failed"}}`)
	}
	return body
}

func buildOpenAIWSHTTPBridgeFailedEvent(responseID, model string, createdAt int64, source []byte, fallbackMessage string) []byte {
	message := strings.TrimSpace(extractOpenAISSEErrorMessage(source))
	if message == "" {
		message = strings.TrimSpace(fallbackMessage)
	}
	if message == "" {
		message = "Upstream response failed"
	}
	errorType := strings.TrimSpace(gjson.GetBytes(source, "error.type").String())
	if errorType == "" {
		errorType = strings.TrimSpace(gjson.GetBytes(source, "response.error.type").String())
	}
	errorCode := strings.TrimSpace(gjson.GetBytes(source, "error.code").String())
	if errorCode == "" {
		errorCode = strings.TrimSpace(gjson.GetBytes(source, "response.error.code").String())
	}
	if errorCode == "" {
		errorCode = errorType
	}
	if errorCode == "" {
		errorCode = "upstream_error"
	}
	errorBody := map[string]any{"code": errorCode, "message": message}
	if errorType != "" {
		errorBody["type"] = errorType
	}
	if createdAt <= 0 {
		createdAt = time.Now().Unix()
	}
	sequenceNumber := openAIResponsesFailedSequenceNumber(source)
	response := map[string]any{
		"id": responseID, "object": "response", "created_at": createdAt,
		"status": "failed", "output": []any{},
		"error": errorBody,
	}
	if model = strings.TrimSpace(model); model != "" {
		response["model"] = model
	}
	body, err := json.Marshal(map[string]any{"type": "response.failed", "sequence_number": sequenceNumber, "response": response})
	if err != nil {
		return []byte(`{"type":"response.failed","sequence_number":` + strconv.FormatInt(sequenceNumber, 10) +
			`,"response":{"object":"response","created_at":` + strconv.FormatInt(createdAt, 10) +
			`,"status":"failed","output":[],"error":{"code":"upstream_error","message":"Upstream response failed"}}}`)
	}
	return body
}

func (s *OpenAIGatewayService) proxyOpenAIWSHTTPBridgeTurn(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	token string,
	payload []byte,
	payloadBytes int,
	originalModel string,
	imageBillingModel string,
	imageSizeTier string,
	imageInputSize string,
	grokCacheIdentity string,
	turn int,
	writeClientMessage func([]byte) error,
) (*OpenAIForwardResult, error) {
	return s.proxyOpenAIWSHTTPBridgeTurnWithFailover(
		ctx,
		c,
		account,
		token,
		payload,
		payloadBytes,
		originalModel,
		imageBillingModel,
		imageSizeTier,
		imageInputSize,
		grokCacheIdentity,
		turn,
		turn == 1,
		writeClientMessage,
	)
}

func (s *OpenAIGatewayService) proxyOpenAIWSHTTPBridgeTurnWithFailover(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	token string,
	payload []byte,
	payloadBytes int,
	originalModel string,
	imageBillingModel string,
	imageSizeTier string,
	imageInputSize string,
	grokCacheIdentity string,
	turn int,
	canFailoverPreOutput bool,
	writeClientMessage func([]byte) error,
) (*OpenAIForwardResult, error) {
	if s == nil {
		return nil, errors.New("service is nil")
	}
	if s.httpUpstream == nil {
		return nil, errors.New("openai http upstream is nil")
	}
	if account == nil {
		return nil, errors.New("account is nil")
	}
	if writeClientMessage == nil {
		return nil, errors.New("client websocket writer is nil")
	}

	body, err := prepareOpenAIWSHTTPBridgeBody(payload)
	if err != nil {
		return nil, fmt.Errorf("prepare http bridge body: %w", err)
	}
	// Codex fingerprint convergence, same as Forward / forwardOpenAIPassthrough. Builders only read
	// staged IDs; without staging, the bridge sends no account-level session_id, so clients without
	// prompt_cache_key get random upstream prompt-cache routing and rarely hit the cache.
	stageCodexFingerprintIDs(c, nil)
	if account.Type == AccountTypeOAuth || account.IsOpenAIOAuthLike() {
		var clientHeaders http.Header
		if c != nil && c.Request != nil {
			clientHeaders = c.Request.Header
		}
		fpIDs := resolveCodexFingerprintIDsFromRequest(account, clientHeaders)
		if fpIDs != nil {
			fpBody, fpChanged, fpErr := applyCodexFingerprintClientMetadataRaw(body, fpIDs)
			if fpErr != nil {
				return nil, fmt.Errorf("apply http bridge codex fingerprint: %w", fpErr)
			}
			if fpChanged {
				body = fpBody
			}
		}
		stageCodexFingerprintIDs(c, fpIDs)
	}
	var clientToolMapping apicompat.ResponsesClientToolMapping
	var bridgeToolState openAIWSHTTPBridgeToolState
	isGrok := account.IsGrok()
	if isGrok {
		body, err = prepareGrokNativeResponsesInput(body)
		if err != nil {
			return nil, err
		}
		body, err = normalizeGrokReplayCallIDs(body)
		if err != nil {
			return nil, err
		}
	}
	if isGrok || (account.Platform == PlatformOpenAI && account.Type == AccountTypeAPIKey) {
		inheritedState, _ := openAIWSHTTPBridgeToolStateFromContext(c)
		toolsPresent := gjson.GetBytes(body, "tools").Exists()
		if isGrok && !toolsPresent && len(inheritedState.LoweredTools) == 0 {
			// The normal adapter can promote completed discovery history on a
			// fresh connection even when the client omitted declarations.
			body, clientToolMapping, err = adaptGrokResponsesClientTools(body)
			toolsPresent = gjson.GetBytes(body, "tools").Exists()
		} else {
			body, clientToolMapping, err = adaptResponsesClientToolsForFunctionUpstreamWithMapping(
				body, "OpenAI WS HTTP bridge", inheritedState.ClientMapping,
			)
		}
		if err != nil {
			return nil, fmt.Errorf("adapt OpenAI WS HTTP bridge client tools: %w", err)
		}
		loweredTools := inheritedState.LoweredTools
		if toolsPresent {
			loweredTools = json.RawMessage(gjson.GetBytes(body, "tools").Raw)
		} else if len(loweredTools) > 0 {
			body, err = sjson.SetRawBytes(body, "tools", loweredTools)
			if err != nil {
				return nil, fmt.Errorf("inherit OpenAI WS HTTP bridge tools: %w", err)
			}
		}
		bridgeToolState = openAIWSHTTPBridgeToolState{ClientMapping: clientToolMapping, LoweredTools: loweredTools}
		if !isGrok {
			setOpenAIWSHTTPBridgeToolState(c, bridgeToolState)
		}
	}

	upstreamCtx, releaseUpstreamCtx := detachUpstreamContext(ctx)
	// cancelRead lets the Grok idle reader abort a blocked upstream read.
	upstreamCtx, cancelRead := context.WithCancelCause(upstreamCtx)
	defer cancelRead(nil)
	var upstreamReq *http.Request
	grokStateCtx := ctx
	if account.Platform == PlatformGrok {
		upstreamModel := resolveGrokWSUpstreamModel(account, body, originalModel)
		grokStateCtx = withGrokTeamRateLimitModel(ctx, upstreamModel)
		grokIntentSourceBody := body
		body, err = patchGrokNativeResponsesBody(body, upstreamModel)
		if err != nil {
			releaseUpstreamCtx()
			return nil, err
		}
		grokMixedCacheIntentBody := append([]byte(nil), body...)
		body, err = applyGrokResponsesCacheIdentity(body, grokIntentSourceBody, grokCacheIdentity, allowsGrokToolFreeCacheAugmentation(c, account))
		if err != nil {
			releaseUpstreamCtx()
			return nil, fmt.Errorf("apply grok prompt cache identity: %w", err)
		}
		body, err = applyGrokFreeResponsesToolCacheRoute(c, body, payload, grokMixedCacheIntentBody, account, grokCacheIdentity)
		if err != nil {
			releaseUpstreamCtx()
			return nil, fmt.Errorf("apply grok Free function-tool cache route: %w", err)
		}
		upstreamReq, err = buildGrokResponsesRequest(upstreamCtx, c, account, body, token, grokCacheIdentity, s.cfg, s.settingService)
	} else {
		upstreamReq, err = s.buildUpstreamRequestOpenAIPassthrough(upstreamCtx, c, account, body, token)
	}
	releaseUpstreamCtx()
	if err != nil {
		return nil, err
	}
	if account.Platform != PlatformGrok && isOpenAIResponsesLiteWebSocketPayload(payload) {
		setHeaderRaw(upstreamReq.Header, responsesLiteHeader, "true")
	}
	if err := applyMappedGPT55LiteCompatibility(upstreamReq, account, body); err != nil {
		return nil, err
	}

	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	if c != nil {
		c.Set("openai_passthrough", true)
		c.Set("openai_ws_http_bridge", true)
	}

	turnStart := time.Now()
	if IsOpenAIWSSessionPreempted(ctx, nil) {
		return nil, context.Cause(ctx)
	}
	if IsOpenAIWSIngressLeaseLost(ctx, nil) {
		return nil, newOpenAIWSIngressLeaseLostCloseError(context.Cause(ctx), false, false)
	}
	resp, err := s.httpUpstream.Do(upstreamReq, proxyURL, account.ID, account.Concurrency)
	if err != nil {
		if IsOpenAIWSSessionPreempted(ctx, err) {
			if cause := context.Cause(ctx); cause != nil {
				return nil, cause
			}
			return nil, err
		}
		if IsOpenAIWSIngressLeaseLost(ctx, err) {
			cause := context.Cause(ctx)
			if cause == nil {
				cause = err
			}
			return nil, newOpenAIWSIngressLeaseLostCloseError(cause, false, false)
		}
		if canFailoverPreOutput {
			return nil, s.handleOpenAIUpstreamTransportError(ctx, c, account, err, true)
		}
		safeErr := sanitizeUpstreamErrorMessage(err.Error())
		_ = writeClientMessage(buildOpenAIWSHTTPBridgeErrorEvent(http.StatusBadGateway, "Upstream request failed"))
		return nil, fmt.Errorf("upstream http bridge request failed: %s", safeErr)
	}
	var closeBodyOnce sync.Once
	closeRespBody := func() {
		closeBodyOnce.Do(func() {
			_ = resp.Body.Close()
		})
	}
	defer closeRespBody()

	if resp.StatusCode >= 400 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, openAIWSHTTPBridgeErrorBodyLimitBytes))
		upstreamMsg := sanitizeUpstreamErrorMessage(strings.TrimSpace(extractUpstreamErrorMessage(respBody)))
		if upstreamMsg == "" {
			upstreamMsg = http.StatusText(resp.StatusCode)
		}
		if resp.StatusCode == http.StatusBadRequest && extractUpstreamErrorCode(respBody) == openAIWSFallbackReasonInvalidEncryptedContent {
			// 记录被上游拒绝的密文摘要；错误照旧透传，下一轮进场时按摘要预剥离。
			s.markOpenAIWSInvalidEncryptedContentLineageFromPayload(c, payload, "ingress_ws_http_bridge_invalid_encrypted_lineage_mark", account.ID, turn)
		}
		shouldFailover := s.shouldFailoverOpenAIUpstreamResponse(ctx, resp.StatusCode, upstreamMsg, respBody)
		if account.Platform == PlatformGrok {
			shouldFailover = s.shouldFailoverGrokUpstreamError(ctx, resp.StatusCode, respBody)
			s.handleGrokAccountUpstreamError(grokStateCtx, account, resp.StatusCode, resp.Header, respBody)
			if canFailoverPreOutput && shouldFailover {
				return nil, &UpstreamFailoverError{
					StatusCode:      resp.StatusCode,
					ResponseHeaders: cloneHeader(resp.Header),
					ResponseBody:    append([]byte(nil), respBody...),
					ClientMessage:   upstreamMsg,
				}
			}
		} else if IsOpenAITeamWorkspaceDeactivated(resp.StatusCode, respBody) {
			// The HTTP bridge returns an UpstreamFailoverError before the ordinary
			// error branch below. Persist the Team breaker first, otherwise a
			// Responses WebSocket request can silently retry without pausing the
			// other OAuth accounts in the same ChatGPT workspace.
			canonicalModel := canonicalOpenAIAccountSchedulingModel(account, originalModel)
			s.handleOpenAIAccountUpstreamError(ctx, account, resp.StatusCode, resp.Header, respBody, canonicalModel)
			if shouldFailover {
				return nil, &UpstreamFailoverError{
					StatusCode:      resp.StatusCode,
					ResponseHeaders: cloneHeader(resp.Header),
					ResponseBody:    append([]byte(nil), respBody...),
					ClientMessage:   upstreamMsg,
				}
			}
		} else if canFailoverPreOutput && shouldFailover {
			canonicalModel := canonicalOpenAIAccountSchedulingModel(account, originalModel)
			s.handleOpenAIAccountUpstreamError(ctx, account, resp.StatusCode, resp.Header, respBody, canonicalModel)
			return nil, &UpstreamFailoverError{
				StatusCode:      resp.StatusCode,
				ResponseHeaders: cloneHeader(resp.Header),
				ResponseBody:    append([]byte(nil), respBody...),
				ClientMessage:   upstreamMsg,
			}
		}
		if account.Platform != PlatformGrok && (shouldFailover || shouldCooldownOpenAITransientUpstreamError(resp.StatusCode, respBody)) {
			canonicalModel := canonicalOpenAIAccountSchedulingModel(account, originalModel)
			s.handleOpenAIAccountUpstreamError(ctx, account, resp.StatusCode, resp.Header, respBody, canonicalModel)
		}
		_ = writeClientMessage(buildOpenAIWSHTTPBridgeErrorEvent(resp.StatusCode, upstreamMsg))
		return nil, fmt.Errorf("upstream http bridge error: status=%d message=%s", resp.StatusCode, upstreamMsg)
	}
	if account.Platform == PlatformGrok {
		s.updateGrokUsageFromResponse(grokStateCtx, account, resp.Header, resp.StatusCode)
	}

	responseID := ""
	var createdAtStamper responsesCreatedAtStamper
	var bareErrorPayload []byte
	bareErrorMessage := ""
	usage := OpenAIUsage{}
	imageCounter := newOpenAIImageOutputCounter()
	var firstTokenMs *int
	reqStream := openAIWSPayloadBoolFromRaw(body, "stream", true)
	eventCount := 0
	tokenEventCount := 0
	terminalEventCount := 0
	replayCollector := &openAIWSToolCallReplayCollector{}
	firstEventType := ""
	lastEventType := ""
	upstreamTerminalEvent := ""
	sawDone := false
	wroteDownstream := false
	var (
		drainMu            sync.Mutex
		clientDisconnected atomic.Bool
		disconnectCause    error
		controlAbortCause  error
		drainTimer         *time.Timer
		drainDone          chan struct{}
	)
	setControlAbort := func(cause error) {
		drainMu.Lock()
		if controlAbortCause == nil {
			controlAbortCause = cause
		}
		if drainTimer != nil {
			if drainTimer.Stop() {
				drainDone = nil
			}
			drainTimer = nil
		}
		drainMu.Unlock()
	}
	getControlAbort := func() error {
		drainMu.Lock()
		cause := controlAbortCause
		drainMu.Unlock()
		return cause
	}
	armCancelDrain := func(cause error) {
		drainMu.Lock()
		if controlAbortCause != nil {
			drainMu.Unlock()
			return
		}
		clientDisconnected.Store(true)
		if disconnectCause == nil && cause != nil {
			disconnectCause = cause
		}
		if drainTimer == nil && drainDone == nil {
			drainTimeout := openAIWSCancelDrainTimeout
			if drainTimeout <= 0 {
				drainMu.Unlock()
				cancelRead(context.Canceled)
				closeRespBody()
				return
			}
			done := make(chan struct{})
			drainDone = done
			drainTimer = time.AfterFunc(drainTimeout, func() {
				defer close(done)
				cancelRead(context.Canceled)
				closeRespBody()
			})
		}
		drainMu.Unlock()
	}
	stopDrainTimer := func() {
		drainMu.Lock()
		timer := drainTimer
		done := drainDone
		drainTimer = nil
		drainDone = nil
		drainMu.Unlock()
		if timer != nil && timer.Stop() {
			return
		}
		if done != nil {
			<-done
		}
	}
	getDisconnectErr := func() error {
		drainMu.Lock()
		cause := disconnectCause
		drainMu.Unlock()
		if cause != nil {
			return cause
		}
		if ctx != nil && ctx.Err() != nil {
			if cCause := context.Cause(ctx); cCause != nil {
				return cCause
			}
			return ctx.Err()
		}
		return io.EOF
	}
	var pendingPrelude [][]byte
	preludeBytes := 0
	const grokPreludeLimit = 64 << 10
	var toolRestorer *apicompat.ResponsesClientToolStreamRestorer
	if hasResponsesClientToolMapping(clientToolMapping) {
		toolRestorer = apicompat.NewResponsesClientToolStreamRestorer(clientToolMapping)
	}
	mappedModel := ""
	if bodyModel := strings.TrimSpace(gjson.GetBytes(body, "model").String()); bodyModel != "" && bodyModel != originalModel {
		mappedModel = bodyModel
	} else if originalModel != "" {
		mappedModel = normalizeOpenAIModelForUpstream(account, account.GetMappedModel(originalModel))
	}
	needModelReplace := mappedModel != "" && originalModel != "" && mappedModel != originalModel
	var mappedModelBytes []byte
	if needModelReplace {
		mappedModelBytes = []byte(mappedModel)
	}

	resultWithUsage := func() *OpenAIForwardResult {
		imageCount := imageCounter.Count()
		result := &OpenAIForwardResult{
			RequestID:             responseID,
			Usage:                 usage,
			Model:                 originalModel,
			UpstreamModel:         mappedModel,
			ServiceTier:           extractOpenAIServiceTierFromBody(body),
			ReasoningEffort:       extractOpenAIReasoningEffortFromBody(body, firstNonEmpty(mappedModel, originalModel)),
			Stream:                reqStream,
			OpenAIWSMode:          true,
			UpstreamTerminalEvent: upstreamTerminalEvent,
			ResponseHeaders:       cloneHeader(resp.Header),
			Duration:              time.Since(turnStart),
			FirstTokenMs:          firstTokenMs,
			ClientDisconnect:      clientDisconnected.Load(),
		}
		if replayInput := replayCollector.Items(); len(replayInput) > 0 {
			result.wsReplayInput = replayInput
			result.wsReplayInputExists = true
		}
		if imageCount > 0 {
			result.ImageCount = imageCount
			result.ImageSize = imageSizeTier
			result.ImageInputSize = imageInputSize
			result.ImageOutputSizes = imageCounter.Sizes()
			result.BillingModel = imageBillingModel
		}
		return result
	}

	// Observe the original control context independently of the detached HTTP
	// request context throughout the SSE read loop (V12-R38/R54/R102):
	// - lease loss / preemption -> immediate upstream read cancellation
	// - deadline exceeded -> immediate abort (never benign client cancellation)
	// - plain client cancellation -> single bounded drain timer (1200ms)
	readFinished := make(chan struct{})
	observerDone := make(chan struct{})
	go func() {
		defer close(observerDone)
		if ctx == nil {
			return
		}
		select {
		case <-readFinished:
			return
		case <-ctx.Done():
			cause := context.Cause(ctx)
			if errors.Is(cause, ErrOpenAIWSIngressLeaseLost) || IsOpenAIWSSessionPreemptedError(cause) {
				setControlAbort(cause)
				cancelRead(cause)
				closeRespBody()
				return
			}
			if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(cause, context.DeadlineExceeded) {
				if cause == nil {
					cause = context.DeadlineExceeded
				}
				setControlAbort(cause)
				cancelRead(cause)
				closeRespBody()
				return
			}
			if cause == nil {
				cause = context.Canceled
			}
			armCancelDrain(cause)
		}
	}()
	defer func() {
		close(readFinished)
		<-observerDone
		stopDrainTimer()
	}()

	// Grok bridge reads are bounded per read, so a silent upstream cannot pin
	// the request or hold the body open past the idle deadline (V06-AC63).
	var bridgeBody io.Reader = resp.Body
	if isGrok {
		bridgeBody = grokReadBodyWithIdleTimeout(upstreamCtx, cancelRead, resp.Body, s.grokWSHTTPBridgeReadInterval(), errGrokBridgeIdleTimeout)
	}
	scanner := bufio.NewScanner(bridgeBody)
	maxLineSize := defaultMaxLineSize
	if s.cfg != nil && s.cfg.Gateway.MaxLineSize > 0 {
		maxLineSize = s.cfg.Gateway.MaxLineSize
	}
	scanBuf := getSSEScannerBuf64K()
	scanner.Buffer(scanBuf[:0], maxLineSize)
	scanner.Split(newBoundedSSESplit(s.cfg, maxLineSize, nil))
	defer putSSEScannerBuf64K(scanBuf)

	for scanner.Scan() {
		line := scanner.Text()
		data, ok := extractOpenAISSEDataLine(line)
		if !ok {
			continue
		}
		trimmedData := strings.TrimSpace(data)
		if trimmedData == "" {
			continue
		}
		if trimmedData == "[DONE]" {
			sawDone = true
			if isGrok {
				break
			}
			continue
		}

		upstreamMessage := []byte(trimmedData)
		if normalized, changed := normalizeCompletedImageGenerationStatus(upstreamMessage); changed {
			upstreamMessage = normalized
		}
		eventType, eventResponseID, _ := parseOpenAIWSEventEnvelope(upstreamMessage)
		if responseID == "" && eventResponseID != "" {
			responseID = eventResponseID
		}
		if eventType != "" {
			eventCount++
			if firstEventType == "" {
				firstEventType = eventType
			}
			lastEventType = eventType
		}
		if isOpenAIWSTokenEvent(eventType) {
			tokenEventCount++
			if firstTokenMs == nil {
				ms := int(time.Since(turnStart).Milliseconds())
				firstTokenMs = &ms
			}
		}
		parseOpenAIWSEventUsage(eventType, upstreamMessage, &usage)
		imageCounter.AddSSEData(upstreamMessage)

		if needModelReplace && len(mappedModelBytes) > 0 && openAIWSEventMayContainModel(eventType) && strings.Contains(trimmedData, mappedModel) {
			upstreamMessage = replaceOpenAIWSMessageModel(upstreamMessage, mappedModel, originalModel)
		}
		if s.toolCorrector != nil && openAIWSEventMayContainToolCalls(eventType) && openAIWSMessageLikelyContainsToolCalls(upstreamMessage) {
			if corrected, changed := s.toolCorrector.CorrectToolCallsInSSEBytes(upstreamMessage); changed {
				upstreamMessage = corrected
			}
		}
		if stamped, changed := createdAtStamper.Stamp(upstreamMessage, eventType); changed {
			upstreamMessage = stamped
		}
		messages := [][]byte{upstreamMessage}
		if toolRestorer != nil {
			restored, changed, restoreErr := toolRestorer.RestoreEvent(upstreamMessage)
			if restoreErr != nil {
				return nil, fmt.Errorf("restore OpenAI WS HTTP bridge client tools: %w", restoreErr)
			}
			if changed {
				messages = restored
			}
		}

		var upstreamEventErr error
		if eventType == "error" {
			errCodeRaw, errTypeRaw, errMsgRaw := parseOpenAIWSErrorEventFields(upstreamMessage)
			errMessage := strings.TrimSpace(errMsgRaw)
			if errMessage == "" {
				errMessage = "upstream error event"
			}
			if fallbackReason, _ := classifyOpenAIWSErrorEventFromRaw(errCodeRaw, errTypeRaw, errMsgRaw); fallbackReason == openAIWSFallbackReasonInvalidEncryptedContent {
				s.markOpenAIWSInvalidEncryptedContentLineageFromPayload(c, payload, "ingress_ws_http_bridge_invalid_encrypted_lineage_mark", account.ID, turn)
			}
			statusCode := openAIWSErrorHTTPStatusFromRaw(errCodeRaw, errTypeRaw)
			shouldFailover := s.shouldFailoverOpenAIUpstreamResponse(ctx, statusCode, errMessage, upstreamMessage)
			if account.Platform == PlatformGrok {
				// SSE error events do not carry an HTTP status. The local status
				// mapper therefore defaults unknown xAI codes (for example
				// new_sensitive) to 502; classify the body as a request-scoped
				// 403 before applying status-based failover or account state.
				if isGrokContentPolicyRejection(http.StatusForbidden, upstreamMessage) {
					shouldFailover = false
				} else {
					shouldFailover = s.shouldFailoverGrokUpstreamError(ctx, statusCode, upstreamMessage)
					s.handleGrokAccountUpstreamError(grokStateCtx, account, statusCode, resp.Header, upstreamMessage)
				}
			} else if shouldFailover {
				accountStatus := statusCode
				if transientStatus := openAIWSPayloadTransientStatus(upstreamMessage); transientStatus != 0 {
					accountStatus = transientStatus
				}
				canonicalModel := canonicalOpenAIAccountSchedulingModel(account, originalModel)
				s.handleOpenAIAccountUpstreamError(ctx, account, accountStatus, resp.Header, upstreamMessage, canonicalModel)
			}
			if clientDisconnected.Load() {
				// Cancellation drain has strict precedence over failover/retry
				// and downstream writes (V12-R54/R73).
				upstreamTerminalEvent = "error"
				return resultWithUsage(), wrapOpenAIWSIngressTurnError("client_disconnected", getDisconnectErr(), wroteDownstream)
			}
			if canFailoverPreOutput && !wroteDownstream && shouldFailover && getControlAbort() == nil && (ctx == nil || ctx.Err() == nil) {
				return nil, &UpstreamFailoverError{
					StatusCode:      statusCode,
					ResponseHeaders: cloneHeader(resp.Header),
					ResponseBody:    append([]byte(nil), upstreamMessage...),
					ClientMessage:   errMessage,
				}
			}
			upstreamEventErr = errors.New(errMessage)
			bareErrorPayload = append(bareErrorPayload[:0], upstreamMessage...)
			bareErrorMessage = errMessage
		}

		if isGrok && turn == 1 && !wroteDownstream && (eventType == "response.created" || eventType == "response.in_progress") && preludeBytes+len(upstreamMessage) <= grokPreludeLimit {
			pendingPrelude = append(pendingPrelude, messages...)
			preludeBytes += len(upstreamMessage)
			continue
		}
		if upstreamEventErr == nil && len(messages) != 0 {
			messages = append(pendingPrelude, messages...)
			pendingPrelude = nil
		}
		for _, message := range messages {
			if upstreamEventErr != nil {
				break
			}
			replayCollector.AddEvent(gjson.GetBytes(message, "type").String(), message)
			if clientDisconnected.Load() || getControlAbort() != nil {
				continue
			}
			if err := writeClientMessage(message); err != nil {
				if isOpenAIWSClientDisconnectError(err) {
					armCancelDrain(err)
					closeStatus, closeReason := summarizeOpenAIWSReadCloseError(err)
					logOpenAIWSModeInfo(
						"ingress_ws_http_bridge_client_disconnected_drain account_id=%d turn=%d close_status=%s close_reason=%s",
						account.ID,
						turn,
						closeStatus,
						truncateOpenAIWSLogValue(SanitizeOpsErrorText(closeReason), openAIWSHeaderValueMaxLen),
					)
				} else {
					return nil, wrapOpenAIWSIngressTurnError(
						"write_client",
						fmt.Errorf("write client websocket event: %w", err),
						wroteDownstream,
					)
				}
			} else {
				wroteDownstream = true
			}
		}

		if upstreamEventErr != nil {
			if clientDisconnected.Load() {
				upstreamTerminalEvent = "error"
				return resultWithUsage(), wrapOpenAIWSIngressTurnError("client_disconnected", getDisconnectErr(), wroteDownstream)
			}
			if getControlAbort() == nil {
				if err := writeClientMessage(buildOpenAIWSHTTPBridgeFailedEvent(responseID, originalModel, createdAtStamper.Value(), bareErrorPayload, bareErrorMessage)); err != nil {
					if isOpenAIWSClientDisconnectError(err) {
						armCancelDrain(err)
						upstreamTerminalEvent = "error"
						return resultWithUsage(), wrapOpenAIWSIngressTurnError("client_disconnected", getDisconnectErr(), wroteDownstream)
					}
					return nil, wrapOpenAIWSIngressTurnError("write_client", fmt.Errorf("write client websocket failed event: %w", err), wroteDownstream)
				}
			}
			upstreamTerminalEvent = "response.failed"
			return resultWithUsage(), upstreamEventErr
		}
		if isOpenAIWSTerminalEvent(eventType) {
			if isGrok && (eventType == "response.completed" || eventType == "response.done") {
				status := gjson.GetBytes(upstreamMessage, "response.status").String()
				if status == "" || status == "completed" {
					setOpenAIWSHTTPBridgeToolState(c, bridgeToolState)
				}
			}
			terminalScheduleModel := mappedModel
			if terminalScheduleModel == "" {
				terminalScheduleModel = canonicalOpenAIAccountSchedulingModel(account, originalModel)
			}
			upstreamTerminalEvent = s.handleOpenAIWSTerminalTransientFailure(ctx, account, terminalScheduleModel, resp.Header, upstreamMessage)
			terminalEventCount++
			firstTokenMsValue := -1
			if firstTokenMs != nil {
				firstTokenMsValue = *firstTokenMs
			}
			disconnected := clientDisconnected.Load()
			logOpenAIWSModeInfo(
				"ingress_ws_http_bridge_turn_completed account_id=%d turn=%d response_id=%s payload_bytes=%d duration_ms=%d events=%d token_events=%d terminal_events=%d first_event=%s last_event=%s first_token_ms=%d client_disconnected=%v",
				account.ID,
				turn,
				summarizeOptionalOpenAIWSIdentifierForLog(responseID),
				payloadBytes,
				time.Since(turnStart).Milliseconds(),
				eventCount,
				tokenEventCount,
				terminalEventCount,
				truncateOpenAIWSLogValue(firstEventType, openAIWSLogValueMaxLen),
				truncateOpenAIWSLogValue(lastEventType, openAIWSLogValueMaxLen),
				firstTokenMsValue,
				disconnected,
			)
			if disconnected {
				return resultWithUsage(), wrapOpenAIWSIngressTurnError("client_disconnected", getDisconnectErr(), wroteDownstream)
			}
			return resultWithUsage(), nil
		}
	}
	if abortCause := getControlAbort(); abortCause != nil {
		if IsOpenAIWSSessionPreemptedError(abortCause) {
			return resultWithUsage(), abortCause
		}
		if errors.Is(abortCause, ErrOpenAIWSIngressLeaseLost) {
			terminalWritten := false
			if wroteDownstream && !clientDisconnected.Load() {
				failed := buildOpenAIResponseFailedData(responseID, originalModel, turnStart.Unix(), nil, "websocket ingress capacity lease lost; please reconnect")
				if writeClientMessage(failed) == nil {
					terminalWritten = true
				}
			}
			upstreamTerminalEvent = "response.failed"
			return resultWithUsage(), newOpenAIWSIngressLeaseLostCloseError(abortCause, terminalWritten, false)
		}
		return resultWithUsage(), wrapOpenAIWSIngressTurnError("read_upstream", abortCause, wroteDownstream)
	}
	if IsOpenAIWSSessionPreempted(ctx, nil) {
		return resultWithUsage(), context.Cause(ctx)
	}
	if IsOpenAIWSIngressLeaseLost(ctx, nil) {
		cause := context.Cause(ctx)
		terminalWritten := false
		if wroteDownstream && !clientDisconnected.Load() {
			failed := buildOpenAIResponseFailedData(responseID, originalModel, turnStart.Unix(), nil, "websocket ingress capacity lease lost; please reconnect")
			if writeClientMessage(failed) == nil {
				terminalWritten = true
			}
		}
		upstreamTerminalEvent = "response.failed"
		return resultWithUsage(), newOpenAIWSIngressLeaseLostCloseError(cause, terminalWritten, false)
	}
	if clientDisconnected.Load() {
		return resultWithUsage(), wrapOpenAIWSIngressTurnError("client_disconnected", getDisconnectErr(), wroteDownstream)
	}
	if err := scanner.Err(); err != nil {
		if isGrok && errors.Is(err, errGrokBridgeIdleTimeout) {
			if clientErr := ctx.Err(); clientErr != nil {
				return resultWithUsage(), clientErr
			}
			if canFailoverPreOutput && !wroteDownstream {
				if failure := s.grokPreOutputIdleFailover(c, account, resp.Header.Get("x-request-id"), s.grokWSHTTPBridgeReadInterval(), false); failure != nil {
					return nil, wrapOpenAIWSIngressTurnError("read_upstream", failure, false)
				}
			}
			return resultWithUsage(), wrapOpenAIWSIngressTurnError("read_upstream", err, wroteDownstream)
		}
		streamErr := fmt.Errorf("read upstream http bridge stream: %w", err)
		if canFailoverPreOutput && !wroteDownstream {
			return nil, s.handleOpenAIUpstreamTransportError(ctx, c, account, streamErr, true)
		}
		return resultWithUsage(), streamErr
	}
	terminalErr := errors.New("upstream http bridge stream ended before terminal event")
	if sawDone {
		terminalErr = errors.New("upstream http bridge stream sent [DONE] before terminal event")
	}
	if canFailoverPreOutput && !wroteDownstream {
		return nil, s.handleOpenAIUpstreamTransportError(ctx, c, account, terminalErr, true)
	}
	return resultWithUsage(), terminalErr
}

func resolveGrokWSCacheIdentity(c *gin.Context, account *Account, payload []byte, originalModel string) (string, error) {
	body, err := prepareOpenAIWSHTTPBridgeBody(payload)
	if err != nil {
		return "", err
	}
	upstreamModel := resolveGrokWSUpstreamModel(account, body, originalModel)
	body, err = prepareGrokNativeResponsesInput(body)
	if err != nil {
		return "", err
	}
	body, err = patchGrokNativeResponsesBody(body, upstreamModel)
	if err != nil {
		return "", err
	}
	// HTTP replay removes previous_response_id and sanitizes metadata. Use
	// the original frame for explicit seeds without restoring them at egress.
	return resolveGrokCacheIdentityFromSeed(c, body, explicitGrokCacheSeed(c, payload, ""), upstreamModel), nil
}

func resolveGrokWSUpstreamModel(account *Account, body []byte, originalModel string) string {
	upstreamModel := strings.TrimSpace(gjson.GetBytes(body, "model").String())
	if account != nil && originalModel != "" {
		if mappedModel := normalizeOpenAIModelForUpstream(account, account.GetMappedModel(originalModel)); mappedModel != "" {
			upstreamModel = mappedModel
		}
	}
	if upstreamModel == "" {
		upstreamModel = grokDefaultResponsesModel
	}
	return upstreamModel
}

var errGrokBridgeIdleTimeout = fmt.Errorf("grok ws http bridge stream idle timeout: %w", context.DeadlineExceeded)

// grokWSHTTPBridgeReadInterval returns the effective upstream-read idle timeout
// for the Grok WS HTTP bridge: the global gateway setting when positive,
// otherwise the Grok-only default (180s). Reuses the same logic as standard
// Grok streams to maintain consistent idle behavior across bridge and native paths.
func (s *OpenAIGatewayService) grokWSHTTPBridgeReadInterval() time.Duration {
	if s == nil || s.cfg == nil {
		return resolveGrokStreamIdleTimeout(0)
	}
	return resolveGrokStreamIdleTimeout(s.cfg.Gateway.StreamDataIntervalTimeout)
}

// grokReadBodyWithIdleTimeout wraps an HTTP response body in a reader that
// enforces an idle-read deadline on each blocked Read. When the interval
// expires, the reader cancels the upstream context and closes the body,
// letting a stalled SSE stream fail fast instead of pinning the request.
// The sentinel error is passed to allow the caller to distinguish idle
// timeouts from other transport failures.
func grokReadBodyWithIdleTimeout(
	ctx context.Context,
	cancel context.CancelCauseFunc,
	body io.Reader,
	interval time.Duration,
	sentinelErr error,
) io.Reader {
	if interval <= 0 || sentinelErr == nil {
		return body
	}
	return &grokBridgeIdleReader{ctx: ctx, cancel: cancel, body: body, interval: interval, sentinel: sentinelErr}
}

type grokBridgeIdleReader struct {
	ctx      context.Context
	cancel   context.CancelCauseFunc
	body     io.Reader
	interval time.Duration
	sentinel error
}

// Read enforces an idle deadline on each blocked upstream read.
// If the read takes longer than the interval, the context is canceled with
// the sentinel error, which propagates to the scanner and signals the caller
// to handle it (failover on turn 1 pre-output, or terminal error after output).
func (r *grokBridgeIdleReader) Read(p []byte) (int, error) {
	if err := context.Cause(r.ctx); err != nil {
		return 0, err
	}
	timer := time.AfterFunc(r.interval, func() {
		r.cancel(r.sentinel)
	})
	n, err := r.body.Read(p)
	if !timer.Stop() {
		// Timer fired; the context is already canceled.
		r.cancel(r.sentinel)
	}
	if cause := context.Cause(r.ctx); cause != nil {
		return n, cause
	}
	return n, err
}
