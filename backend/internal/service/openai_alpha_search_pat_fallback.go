package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// openAIAlphaSearchPATFallbackEndpoint is the Responses path the PAT fallback
// reports as the upstream endpoint. The request itself goes to the fixed
// chatgptCodexURL constant.
const openAIAlphaSearchPATFallbackEndpoint = "/v1/responses"

var errOpenAIAlphaSearchPATStreamIncomplete = errors.New("alpha search PAT fallback stream did not complete")

// forwardAlphaSearchPATViaResponses serves a standalone alpha/search request for
// a Codex PAT account through the hosted web_search tool on the fixed Codex
// Responses endpoint. The standalone search endpoint rejects PAT credentials
// with no_matching_rule, so this path replaces it for PAT accounts only.
//
// Billing: a successful fallback reports exactly one WebSearchCalls. A failed
// or incomplete stream writes nothing downstream and returns a failover error.
func (s *OpenAIGatewayService) forwardAlphaSearchPATViaResponses(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	alphaBody []byte,
	token string,
	proxyURL string,
	requestedModel string,
	upstreamModel string,
) (*OpenAIForwardResult, error) {
	if upstreamModel == "" {
		upstreamModel = requestedModel
	}
	responsesBody, err := buildOpenAIAlphaSearchResponsesWebSearchBody(alphaBody, upstreamModel)
	if err != nil {
		return nil, err
	}
	req, err := s.buildOpenAIAlphaSearchPATRequest(ctx, account, responsesBody, token)
	if err != nil {
		return nil, err
	}
	SetActualOpenAIUpstreamEndpoint(c, openAIAlphaSearchPATFallbackEndpoint)

	upstreamStart := time.Now()
	resp, err := s.httpUpstream.Do(req, proxyURL, account.ID, account.Concurrency)
	SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, time.Since(upstreamStart).Milliseconds())
	if err != nil {
		return nil, s.handleOpenAIUpstreamTransportError(ctx, c, account, err, true)
	}
	defer func() { _ = resp.Body.Close() }()

	// Even an oversized or unreadable stream is uncommitted; let the handler
	// try another account or write the single terminal error.
	raw, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, nil)
	if err != nil {
		return nil, &UpstreamFailoverError{StatusCode: http.StatusBadGateway}
	}

	status := resp.StatusCode
	if status < http.StatusOK || status >= http.StatusMultipleChoices {
		// Every non-2xx status, including 3xx (redirects are never followed), is a
		// failure. Nothing is written downstream, and the raw provider body is not
		// forwarded to the client. The handler maps the failover error.
		if status >= http.StatusBadRequest {
			message := sanitizeUpstreamErrorMessage(strings.TrimSpace(extractUpstreamErrorMessage(raw)))
			if s.shouldFailoverOpenAIUpstreamResponse(ctx, status, message, raw) && status != http.StatusUnauthorized {
				s.handleOpenAIAccountUpstreamError(ctx, account, status, resp.Header, raw)
			}
		}
		return nil, &UpstreamFailoverError{StatusCode: status, ResponseHeaders: resp.Header.Clone()}
	}

	alphaResp, err := openAIAlphaSearchResponseFromCompletedSSE(raw)
	if err != nil {
		// Non-completed or malformed stream: no downstream bytes are written.
		return nil, &UpstreamFailoverError{StatusCode: http.StatusBadGateway}
	}

	s.UpdateCodexUsageSnapshotFromHeaders(ctx, account.ID, resp.Header)
	c.Data(http.StatusOK, "application/json", alphaResp)
	return &OpenAIForwardResult{
		RequestID:        strings.TrimSpace(resp.Header.Get("x-request-id")),
		Model:            requestedModel,
		UpstreamModel:    upstreamModel,
		UpstreamEndpoint: openAIAlphaSearchPATFallbackEndpoint,
		ResponseHeaders:  resp.Header.Clone(),
		Duration:         time.Since(upstreamStart),
		WebSearchCalls:   1,
	}, nil
}

// buildOpenAIAlphaSearchPATRequest builds the fallback POST. The destination is
// the fixed chatgptCodexURL, and redirects are disabled on the request context.
func (s *OpenAIGatewayService) buildOpenAIAlphaSearchPATRequest(ctx context.Context, account *Account, body []byte, token string) (*http.Request, error) {
	if account == nil {
		return nil, fmt.Errorf("account is required")
	}
	if strings.TrimSpace(token) == "" {
		return nil, fmt.Errorf("access token is required")
	}
	ctx = WithHTTPUpstreamRedirectsDisabled(WithHTTPUpstreamProfile(ctx, HTTPUpstreamProfileOpenAI))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, chatgptCodexURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("OpenAI-Beta", "responses=experimental")
	req.Host = "chatgpt.com"
	if accountID := strings.TrimSpace(account.GetChatGPTAccountID()); accountID != "" {
		req.Header.Set("ChatGPT-Account-Id", accountID)
	}
	req.Header.Set("Version", codexCLIVersion)
	req.Header.Set("Originator", "codex_cli_rs")
	req.Header.Set("User-Agent", codexCLIUserAgent)
	enforceCodexIdentityHeadersWithUA(req.Header, s.codexIdentityOverrideUA(account))
	// This fixed OAuth endpoint does not accept caller headers or account header overrides.
	return req, nil
}

// openAIAlphaSearchResponseFromCompletedSSE converts a Responses SSE stream into
// the alpha/search response shape. It fails unless the stream contains a
// response.completed event with status "completed". Any data block that is not
// valid JSON, and any failed, incomplete, or error event, also fails.
func openAIAlphaSearchResponseFromCompletedSSE(body []byte) ([]byte, error) {
	text := strings.ReplaceAll(string(body), "\r\n", "\n")
	var output strings.Builder
	var completed map[string]any
	results := make([]any, 0)
	seenURLs := make(map[string]struct{})

	for _, block := range strings.Split(text, "\n\n") {
		data := openAIAlphaSearchSSEData(block)
		if data == "" || data == "[DONE]" {
			continue
		}
		if !gjson.Valid(data) {
			return nil, errOpenAIAlphaSearchPATStreamIncomplete
		}
		var event map[string]any
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			return nil, errOpenAIAlphaSearchPATStreamIncomplete
		}
		switch event["type"] {
		case "response.output_text.delta":
			if delta, _ := event["delta"].(string); delta != "" {
				output.WriteString(delta)
			}
		case "response.completed":
			response, _ := event["response"].(map[string]any)
			if response == nil || response["status"] != "completed" || completed != nil {
				// Missing, non-completed, or duplicate terminal events all fail.
				return nil, errOpenAIAlphaSearchPATStreamIncomplete
			}
			if !openAIAlphaSearchCompletedWebSearchEvidence(response) {
				// Without a completed web_search_call, the search was not executed and must not bill.
				return nil, errOpenAIAlphaSearchPATStreamIncomplete
			}
			completed = response
		case "response.failed", "response.incomplete", "error":
			return nil, errOpenAIAlphaSearchPATStreamIncomplete
		}
		collectOpenAIAlphaSearchURLCitations(event, &results, seenURLs)
	}
	if completed == nil {
		return nil, errOpenAIAlphaSearchPATStreamIncomplete
	}

	out := output.String()
	if strings.TrimSpace(out) == "" {
		out = extractOpenAIResponsesCompletedText(completed)
	}
	collectOpenAIAlphaSearchURLCitations(completed, &results, seenURLs)

	resp := map[string]any{"output": out}
	if len(results) > 0 {
		resp["results"] = results
	}
	return json.Marshal(resp)
}
