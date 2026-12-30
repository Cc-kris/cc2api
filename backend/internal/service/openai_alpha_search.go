package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const (
	chatgptCodexAlphaSearchURL   = "https://chatgpt.com/backend-api/codex/alpha/search"
	openAIPlatformAlphaSearchURL = "https://api.openai.com/v1/alpha/search"
)

// openAIAlphaSearchUnsupportedBodyFields lists Responses-only fields that the
// standalone alpha/search protocol rejects. Only the search path removes them.
var openAIAlphaSearchUnsupportedBodyFields = [...]string{
	"prompt_cache_key",
	"prompt_cache_retention",
	"store",
}

// sanitizeOpenAIAlphaSearchBody removes Responses-only fields from a search
// body. When no field is present, it returns the original slice unchanged.
// Unparseable bodies and non-object JSON are also returned unchanged.
func sanitizeOpenAIAlphaSearchBody(body []byte) ([]byte, error) {
	if len(body) == 0 {
		return body, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil || obj == nil {
		return body, nil
	}
	changed := false
	for _, field := range openAIAlphaSearchUnsupportedBodyFields {
		if _, ok := obj[field]; ok {
			delete(obj, field)
			changed = true
		}
	}
	if !changed {
		return body, nil
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// openAIAlphaSearchURL selects the native alpha/search target. OAuth accounts
// use the fixed ChatGPT Codex endpoint. API-key accounts use a validated base
// URL when one is configured, and the platform endpoint otherwise.
func (s *OpenAIGatewayService) openAIAlphaSearchURL(account *Account) (string, error) {
	if account == nil {
		return "", fmt.Errorf("account is required")
	}
	switch account.Type {
	case AccountTypeOAuth:
		return chatgptCodexAlphaSearchURL, nil
	case AccountTypeSetupToken:
		if account.IsOpenAIOAuthLike() {
			return chatgptCodexAlphaSearchURL, nil
		}
		return openaiPlatformAPIURL, nil
	case AccountTypeAPIKey:
		baseURL := account.GetOpenAIBaseURL()
		if baseURL == "" {
			return openAIPlatformAlphaSearchURL, nil
		}
		if s == nil {
			return "", fmt.Errorf("service is required to validate base_url")
		}
		validatedURL, err := s.validateUpstreamBaseURL(baseURL)
		if err != nil {
			return "", err
		}
		return buildOpenAIEndpointURL(validatedURL, "/v1/alpha/search"), nil
	default:
		return "", fmt.Errorf("unsupported OpenAI account type: %s", account.Type)
	}
}

// buildOpenAIAlphaSearchRequest builds the native alpha/search POST. It takes
// the bearer token as an argument and does not resolve credentials itself.
// The inbound query string is merged into the target URL. Responses-only
// headers are removed. The caller supplies the body after sanitizing it.
func (s *OpenAIGatewayService) buildOpenAIAlphaSearchRequest(ctx context.Context, c *gin.Context, account *Account, body []byte, token string) (*http.Request, error) {
	if account == nil {
		return nil, fmt.Errorf("account is required")
	}
	if strings.TrimSpace(token) == "" {
		return nil, fmt.Errorf("access token is required")
	}
	targetURL, err := s.openAIAlphaSearchURL(account)
	if err != nil {
		return nil, err
	}
	parsedURL, err := url.Parse(targetURL)
	if err != nil {
		return nil, fmt.Errorf("parse alpha search URL: %w", err)
	}
	if c != nil && c.Request != nil && c.Request.URL != nil {
		query := parsedURL.Query()
		for key, values := range c.Request.URL.Query() {
			for _, value := range values {
				query.Add(key, value)
			}
		}
		parsedURL.RawQuery = query.Encode()
	}

	ctx = WithHTTPUpstreamRedirectsDisabled(WithHTTPUpstreamProfile(ctx, HTTPUpstreamProfileOpenAI))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, parsedURL.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if account.UsesOpenAICodexProtocol() {
		req.Host = "chatgpt.com"
		setOpenAIChatGPTAccountHeaders(req.Header, account)
		if c != nil && c.Request != nil {
			if metadata := strings.TrimSpace(c.GetHeader("X-Codex-Turn-Metadata")); metadata != "" {
				req.Header.Set("X-Codex-Turn-Metadata", metadata)
			}
		}
		enforceCodexIdentityHeadersWithUA(req.Header, s.codexIdentityOverrideUA(account))
	}
	account.ApplyHeaderOverrides(req.Header)
	stripOpenAIAlphaSearchResponsesHeaders(req.Header)
	return req, nil
}

// ForwardAlphaSearch proxies the standalone Codex alpha/search request for an
// existing OpenAI account. It does not create or alter account credentials.
// The URL is validated before any token lookup, so an unsupported account type
// fails without touching credentials.
func (s *OpenAIGatewayService) ForwardAlphaSearch(ctx context.Context, c *gin.Context, account *Account, body []byte) (*OpenAIForwardResult, error) {
	if s == nil || c == nil || account == nil {
		return nil, fmt.Errorf("service, context, and account are required")
	}
	if !account.IsOpenAI() || !account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityAlphaSearch) {
		return nil, fmt.Errorf("unsupported OpenAI account type or search capability")
	}
	if _, err := s.openAIAlphaSearchURL(account); err != nil {
		return nil, err
	}
	modelResult := gjson.GetBytes(body, "model")
	requestedModel := strings.TrimSpace(modelResult.String())
	if modelResult.Type != gjson.String || requestedModel == "" {
		return nil, fmt.Errorf("model is required")
	}

	upstreamModel := normalizeOpenAIModelForUpstream(account, account.GetMappedModel(requestedModel))
	if upstreamModel != "" && upstreamModel != requestedModel {
		body = ReplaceModelInBody(body, upstreamModel)
	}
	sanitized, err := sanitizeOpenAIAlphaSearchBody(body)
	if err != nil {
		return nil, fmt.Errorf("sanitize alpha search body: %w", err)
	}

	// A PAT account with a proxy ID but no loaded proxy must not dispatch direct.
	// Fail over before any credential lookup. Ordinary accounts are unchanged.
	if account.IsOpenAIPersonalAccessToken() && account.ProxyID != nil && account.Proxy == nil {
		return nil, &UpstreamFailoverError{StatusCode: http.StatusBadGateway}
	}

	token, _, err := s.GetAccessToken(ctx, account)
	if err != nil {
		return nil, err
	}

	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	// Codex PAT accounts cannot use standalone alpha/search (no_matching_rule),
	// so they take the hosted web_search Responses path instead.
	if account.IsOpenAIPersonalAccessToken() {
		return s.forwardAlphaSearchPATViaResponses(ctx, c, account, sanitized, token, proxyURL, requestedModel, upstreamModel)
	}

	req, err := s.buildOpenAIAlphaSearchRequest(ctx, c, account, sanitized, token)
	if err != nil {
		return nil, err
	}

	upstreamStart := time.Now()
	resp, err := s.httpUpstream.Do(req, proxyURL, account.ID, account.Concurrency)
	SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, time.Since(upstreamStart).Milliseconds())
	if err != nil {
		return nil, s.handleOpenAIUpstreamTransportError(ctx, c, account, err, true)
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
	if err != nil {
		return nil, fmt.Errorf("read alpha search response: %w", err)
	}

	status := resp.StatusCode
	if status >= http.StatusBadRequest {
		endpointUnsupported := account.Type == AccountTypeAPIKey && (status == http.StatusNotFound || status == http.StatusMethodNotAllowed)
		message := sanitizeUpstreamErrorMessage(strings.TrimSpace(extractUpstreamErrorMessage(respBody)))
		if endpointUnsupported || s.shouldFailoverOpenAIUpstreamResponse(ctx, status, message, respBody) {
			// Tool endpoint rejection does not establish globally invalid credentials.
			if status != http.StatusUnauthorized && status != http.StatusNotFound && status != http.StatusMethodNotAllowed {
				s.handleOpenAIAccountUpstreamError(ctx, account, status, resp.Header, respBody, canonicalOpenAIAccountSchedulingModel(account, upstreamModel))
			}
			return nil, &UpstreamFailoverError{StatusCode: status, ResponseBody: respBody, ResponseHeaders: resp.Header.Clone()}
		}
		if gjson.ValidBytes(respBody) && gjson.GetBytes(respBody, "error").IsObject() {
			c.Data(status, "application/json", respBody)
		} else {
			c.JSON(status, gin.H{"error": gin.H{"type": "upstream_error", "message": "Upstream search request failed"}})
		}
		return nil, fmt.Errorf("alpha search upstream status %d", status)
	}
	if status < http.StatusOK || status >= http.StatusMultipleChoices || !gjson.ValidBytes(respBody) || !gjson.ParseBytes(respBody).IsObject() || gjson.GetBytes(respBody, "error").IsObject() {
		return nil, &UpstreamFailoverError{StatusCode: http.StatusBadGateway}
	}

	s.UpdateCodexUsageSnapshotFromHeaders(ctx, account.ID, resp.Header)
	writeOpenAIPassthroughResponseHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	c.Data(status, "application/json", respBody)

	return &OpenAIForwardResult{
		RequestID:      strings.TrimSpace(resp.Header.Get("x-request-id")),
		Model:          requestedModel,
		UpstreamModel:  upstreamModel,
		Duration:       time.Since(upstreamStart),
		WebSearchCalls: 1,
	}, nil
}

// stripOpenAIAlphaSearchResponsesHeaders removes headers that belong to
// Responses sub-requests. The standalone search protocol does not send them.
func stripOpenAIAlphaSearchResponsesHeaders(headers http.Header) {
	if headers == nil {
		return
	}
	for _, key := range []string{
		"OpenAI-Beta",
		"Session_ID",
		"Conversation_ID",
		"X-Codex-Beta-Features",
		"X-Codex-Turn-State",
		responsesLiteHeaderKey,
	} {
		headers.Del(key)
	}
}
