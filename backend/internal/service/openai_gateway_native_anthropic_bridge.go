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
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/util/responseheaders"
	"github.com/gin-gonic/gin"
)

func (s *OpenAIGatewayService) sendNativeAnthropicUpstreamRequest(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	payload []byte,
	stream bool,
) (*http.Response, error) {
	token, _, err := s.getRequestCredential(ctx, c, account)
	if err != nil || strings.TrimSpace(token) == "" {
		if err == nil {
			err = errors.New("api_key not found in credentials")
		}
		return nil, err
	}
	baseURL := account.GetOpenAIBaseURLForProtocol(OpenAIAPIProtocolAnthropic)
	validatedURL, err := s.validateUpstreamBaseURL(baseURL)
	if err != nil {
		return nil, fmt.Errorf("invalid anthropic base_url: %w", err)
	}
	upstreamCtx, releaseUpstreamCtx := detachUpstreamContext(ctx)
	req, err := http.NewRequestWithContext(upstreamCtx, http.MethodPost, buildOpenAIEndpointURL(validatedURL, "/v1/messages"), bytes.NewReader(payload))
	releaseUpstreamCtx()
	if err != nil {
		return nil, fmt.Errorf("build Anthropic Messages request: %w", err)
	}
	req = req.WithContext(WithHTTPUpstreamProfile(req.Context(), HTTPUpstreamProfileOpenAI))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", token)
	req.Header.Set("anthropic-version", "2023-06-01")
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	}
	account.ApplyHeaderOverrides(req.Header)
	proxyURL := ""
	if account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	resp, err := s.httpUpstream.Do(req, proxyURL, account.ID, max(account.Concurrency, 1))
	if err != nil {
		return nil, s.handleOpenAIUpstreamTransportError(ctx, c, account, err, false)
	}
	if resp.StatusCode >= http.StatusBadRequest {
		defer func() { _ = resp.Body.Close() }()
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		upstreamMsg := sanitizeUpstreamErrorMessage(extractUpstreamErrorMessage(respBody))
		if account.IsPoolMode() && account.IsPoolModeRetryableStatus(resp.StatusCode) && !isUserContentRejectionBody(respBody) && !isOpenAIDeterministicRequestError(resp.StatusCode, respBody) {
			resp.Body = io.NopCloser(bytes.NewReader(respBody))
			return nil, poolModeStatusFailover(resp, account)
		}
		if s.shouldFailoverOpenAIUpstreamResponse(ctx, resp.StatusCode, upstreamMsg, respBody) {
			s.handleOpenAIAccountUpstreamError(ctx, account, resp.StatusCode, resp.Header, respBody)
			return nil, &UpstreamFailoverError{StatusCode: resp.StatusCode, ResponseBody: respBody, ResponseHeaders: resp.Header.Clone()}
		}
		resp.Body = io.NopCloser(bytes.NewReader(respBody))
		_, err = s.handleAnthropicErrorResponse(resp, c, account)
		return nil, err
	}
	return resp, nil
}

// forwardResponsesViaNativeAnthropic converts an inbound OpenAI Responses
// request to Anthropic Messages and forwards it to the account's native
// Anthropic endpoint, converting the response back to Responses wire format.
func (s *OpenAIGatewayService) forwardResponsesViaNativeAnthropic(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	defaultMappedModel string,
) (*OpenAIForwardResult, error) {
	startTime := time.Now()
	SetActualOpenAIUpstreamEndpoint(c, "/v1/messages")

	var responsesReq apicompat.ResponsesRequest
	if err := json.Unmarshal(body, &responsesReq); err != nil {
		writeResponsesError(c, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
		return nil, fmt.Errorf("parse responses request: %w", err)
	}
	originalModel := strings.TrimSpace(responsesReq.Model)
	if originalModel == "" {
		writeResponsesError(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return nil, errors.New("model is required")
	}
	clientStream := responsesReq.Stream
	billingModel := resolveOpenAIForwardModel(account, originalModel, defaultMappedModel)
	upstreamModel := normalizeOpenAIModelForUpstream(account, billingModel)
	responsesReq.Model = upstreamModel

	anthropicReq, err := apicompat.ResponsesToAnthropicRequest(&responsesReq)
	if err != nil {
		writeResponsesError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, fmt.Errorf("convert responses to anthropic: %w", err)
	}
	normalizeGLM53AnthropicRequest(anthropicReq, upstreamModel)
	anthropicReq.Stream = clientStream
	payload, err := json.Marshal(anthropicReq)
	if err != nil {
		return nil, fmt.Errorf("marshal anthropic request: %w", err)
	}

	resp, err := s.sendNativeAnthropicUpstreamRequest(ctx, c, account, payload, clientStream)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if !clientStream {
		respBody, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
		if err != nil {
			return nil, fmt.Errorf("read native Anthropic response: %w", err)
		}
		var message apicompat.AnthropicResponse
		if err := json.Unmarshal(respBody, &message); err != nil {
			return nil, fmt.Errorf("parse native Anthropic response: %w", err)
		}
		responsesResp := apicompat.AnthropicToResponsesResponse(&message)
		if responsesResp != nil {
			responsesResp.Model = originalModel
		}
		if s.responseHeaderFilter != nil {
			responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
		}
		c.JSON(http.StatusOK, responsesResp)
		return &OpenAIForwardResult{
			RequestID: resp.Header.Get("x-request-id"),
			ResponseID: message.ID,
			Usage: OpenAIUsage{
				InputTokens:              message.Usage.InputTokens,
				OutputTokens:             message.Usage.OutputTokens,
				CacheReadInputTokens:     message.Usage.CacheReadInputTokens,
				CacheCreationInputTokens: message.Usage.CacheCreationInputTokens,
			},
			Model:                  originalModel,
			BillingModel:           billingModel,
			UpstreamModel:          upstreamModel,
			Stream:                 false,
			Duration:               time.Since(startTime),
			UpstreamBillingPayload: append([]byte(nil), respBody...),
		}, nil
	}

	if s.responseHeaderFilter != nil {
		responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	}
	c.Writer.Header().Set("Content-Type", "text/event-stream")
	c.Writer.Header().Set("Cache-Control", "no-cache")
	c.Writer.Header().Set("Connection", "keep-alive")

	state := apicompat.NewAnthropicEventToResponsesState()
	state.Model = originalModel
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), defaultMaxLineSize)
	var usage OpenAIUsage
	var responseID string
	var firstTokenMs *int

	writeResponsesEvent := func(evt apicompat.ResponsesStreamEvent) error {
		data, err := json.Marshal(evt)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", evt.Type, data)
		return err
	}

	for scanner.Scan() {
		trimmed := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(trimmed, "data:") {
			continue
		}
		raw := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
		if raw == "" || raw == "[DONE]" {
			continue
		}
		var event apicompat.AnthropicStreamEvent
		if err := json.Unmarshal([]byte(raw), &event); err != nil {
			continue
		}
		if event.Message != nil {
			responseID = event.Message.ID
			usage = OpenAIUsage{
				InputTokens:              event.Message.Usage.InputTokens,
				OutputTokens:             event.Message.Usage.OutputTokens,
				CacheReadInputTokens:     event.Message.Usage.CacheReadInputTokens,
				CacheCreationInputTokens: event.Message.Usage.CacheCreationInputTokens,
			}
		}
		if event.Usage != nil {
			usage.OutputTokens = event.Usage.OutputTokens
		}
		events := apicompat.AnthropicEventToResponsesEvents(&event, state)
		for _, evt := range events {
			if firstTokenMs == nil {
				ms := int(time.Since(startTime).Milliseconds())
				firstTokenMs = &ms
			}
			if err := writeResponsesEvent(evt); err != nil {
				return nil, fmt.Errorf("write Responses stream event: %w", err)
			}
		}
		if len(events) > 0 {
			c.Writer.Flush()
		}
	}
	if err := scanner.Err(); err != nil && !errors.Is(err, context.Canceled) {
		return nil, fmt.Errorf("read native Anthropic stream: %w", err)
	}
	for _, evt := range apicompat.FinalizeAnthropicResponsesStream(state) {
		if err := writeResponsesEvent(evt); err != nil {
			return nil, fmt.Errorf("write final Responses stream event: %w", err)
		}
	}
	c.Writer.Flush()
	return &OpenAIForwardResult{
		RequestID:     resp.Header.Get("x-request-id"),
		ResponseID:    responseID,
		Usage:         usage,
		Model:         originalModel,
		BillingModel:  billingModel,
		UpstreamModel: upstreamModel,
		Stream:        true,
		Duration:      time.Since(startTime),
		FirstTokenMs:  firstTokenMs,
	}, nil
}

// forwardChatCompletionsViaNativeAnthropic converts an inbound OpenAI Chat
// Completions request (CC → Responses → Anthropic) and forwards it to the
// account's native Anthropic endpoint, converting the response back to Chat Completions.
func (s *OpenAIGatewayService) forwardChatCompletionsViaNativeAnthropic(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	defaultMappedModel string,
) (*OpenAIForwardResult, error) {
	startTime := time.Now()
	SetActualOpenAIUpstreamEndpoint(c, "/v1/messages")

	var chatReq apicompat.ChatCompletionsRequest
	if err := json.Unmarshal(body, &chatReq); err != nil {
		writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", "Failed to parse request body")
		return nil, fmt.Errorf("parse chat completions request: %w", err)
	}
	originalModel := strings.TrimSpace(chatReq.Model)
	if originalModel == "" {
		writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", "model is required")
		return nil, errors.New("model is required")
	}
	clientStream := chatReq.Stream
	responsesReq, err := chatCompletionsToResponses(s.cfg, &chatReq)
	if err != nil {
		writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", "Failed to convert request")
		return nil, fmt.Errorf("convert chat completions to responses: %w", err)
	}
	billingModel := resolveOpenAIForwardModel(account, originalModel, defaultMappedModel)
	upstreamModel := normalizeOpenAIModelForUpstream(account, billingModel)
	responsesReq.Model = upstreamModel

	anthropicReq, err := apicompat.ResponsesToAnthropicRequest(responsesReq)
	if err != nil {
		writeChatCompletionsError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, fmt.Errorf("convert responses to anthropic: %w", err)
	}
	normalizeGLM53AnthropicRequest(anthropicReq, upstreamModel)
	anthropicReq.Stream = clientStream
	payload, err := json.Marshal(anthropicReq)
	if err != nil {
		return nil, fmt.Errorf("marshal anthropic request: %w", err)
	}

	resp, err := s.sendNativeAnthropicUpstreamRequest(ctx, c, account, payload, clientStream)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if !clientStream {
		respBody, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
		if err != nil {
			return nil, fmt.Errorf("read native Anthropic response: %w", err)
		}
		var message apicompat.AnthropicResponse
		if err := json.Unmarshal(respBody, &message); err != nil {
			return nil, fmt.Errorf("parse native Anthropic response: %w", err)
		}
		responsesResp := apicompat.AnthropicToResponsesResponse(&message)
		chatResp := apicompat.ResponsesToChatCompletions(responsesResp, originalModel)
		if s.responseHeaderFilter != nil {
			responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
		}
		c.JSON(http.StatusOK, chatResp)
		return &OpenAIForwardResult{
			RequestID:  resp.Header.Get("x-request-id"),
			ResponseID: message.ID,
			Usage: OpenAIUsage{
				InputTokens:              message.Usage.InputTokens,
				OutputTokens:             message.Usage.OutputTokens,
				CacheReadInputTokens:     message.Usage.CacheReadInputTokens,
				CacheCreationInputTokens: message.Usage.CacheCreationInputTokens,
			},
			Model:                  originalModel,
			BillingModel:           billingModel,
			UpstreamModel:          upstreamModel,
			Stream:                 false,
			Duration:               time.Since(startTime),
			UpstreamBillingPayload: append([]byte(nil), respBody...),
		}, nil
	}

	if s.responseHeaderFilter != nil {
		responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	}
	c.Writer.Header().Set("Content-Type", "text/event-stream")
	c.Writer.Header().Set("Cache-Control", "no-cache")
	c.Writer.Header().Set("Connection", "keep-alive")

	anthState := apicompat.NewAnthropicEventToResponsesState()
	anthState.Model = originalModel
	ccState := apicompat.NewResponsesEventToChatState()
	ccState.Model = originalModel
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), defaultMaxLineSize)
	var usage OpenAIUsage
	var responseID string
	var firstTokenMs *int

	writeChunk := func(chunk apicompat.ChatCompletionsChunk) error {
		sse, err := apicompat.ChatChunkToSSE(chunk)
		if err != nil {
			return err
		}
		_, err = fmt.Fprint(c.Writer, sse)
		return err
	}

	for scanner.Scan() {
		trimmed := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(trimmed, "data:") {
			continue
		}
		raw := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
		if raw == "" || raw == "[DONE]" {
			continue
		}
		var event apicompat.AnthropicStreamEvent
		if err := json.Unmarshal([]byte(raw), &event); err != nil {
			continue
		}
		if event.Message != nil {
			responseID = event.Message.ID
			usage = OpenAIUsage{
				InputTokens:              event.Message.Usage.InputTokens,
				OutputTokens:             event.Message.Usage.OutputTokens,
				CacheReadInputTokens:     event.Message.Usage.CacheReadInputTokens,
				CacheCreationInputTokens: event.Message.Usage.CacheCreationInputTokens,
			}
		}
		if event.Usage != nil {
			usage.OutputTokens = event.Usage.OutputTokens
		}
		wrote := false
		for _, resEvt := range apicompat.AnthropicEventToResponsesEvents(&event, anthState) {
			for _, chunk := range apicompat.ResponsesEventToChatChunks(&resEvt, ccState) {
				if firstTokenMs == nil {
					ms := int(time.Since(startTime).Milliseconds())
					firstTokenMs = &ms
				}
				if err := writeChunk(chunk); err != nil {
					return nil, fmt.Errorf("write Chat Completions stream chunk: %w", err)
				}
				wrote = true
			}
		}
		if wrote {
			c.Writer.Flush()
		}
	}
	if err := scanner.Err(); err != nil && !errors.Is(err, context.Canceled) {
		return nil, fmt.Errorf("read native Anthropic stream: %w", err)
	}
	for _, resEvt := range apicompat.FinalizeAnthropicResponsesStream(anthState) {
		for _, chunk := range apicompat.ResponsesEventToChatChunks(&resEvt, ccState) {
			if err := writeChunk(chunk); err != nil {
				return nil, fmt.Errorf("write final Chat Completions stream chunk: %w", err)
			}
		}
	}
	for _, chunk := range apicompat.FinalizeResponsesChatStream(ccState) {
		if err := writeChunk(chunk); err != nil {
			return nil, fmt.Errorf("write final Chat Completions stream chunk: %w", err)
		}
	}
	_, _ = fmt.Fprint(c.Writer, "data: [DONE]\n\n")
	c.Writer.Flush()
	return &OpenAIForwardResult{
		RequestID:     resp.Header.Get("x-request-id"),
		ResponseID:    responseID,
		Usage:         usage,
		Model:         originalModel,
		BillingModel:  billingModel,
		UpstreamModel: upstreamModel,
		Stream:        true,
		Duration:      time.Since(startTime),
		FirstTokenMs:  firstTokenMs,
	}, nil
}
