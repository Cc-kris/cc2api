package service

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

type openAIUnarySSETerminal struct {
	kind     string
	payload  []byte
	response []byte
}

// inspectOpenAIUnarySSE looks for the last typed terminal before [DONE] in an
// already bounded unary body. A bare error cannot supersede a typed terminal.
// This does not change live streaming, which has to finish at the first
// deliverable terminal rather than waiting for later data or EOF.
func inspectOpenAIUnarySSE(body string) (string, openAIUnarySSETerminal) {
	var parser openAICompatSSEFrameParser
	var terminal, bare openAIUnarySSETerminal
	var terminalID string
	var frameStart, frameEnd, bodyStart, terminalEnd, doneEnd int
	selectTerminal := func(next openAIUnarySSETerminal, id string, end int) {
		// Do not reconstruct or account for output from a prior failed attempt
		// or a different response. Keep deltas for repeated terminals of one ID.
		if terminal.kind == "response.failed" || (terminalID != "" && id != "" && terminalID != id) {
			bodyStart = terminalEnd
			terminalID = ""
		}
		if id != "" {
			terminalID = id
		}
		terminal, terminalEnd = next, end
	}
	observe := func(data []byte, frameEvent string, end int) {
		if string(data) == "[DONE]" {
			doneEnd = end
			return
		}
		if !gjson.ValidBytes(data) {
			return
		}
		event := strings.TrimSpace(gjson.GetBytes(data, "type").String())
		if event == "" {
			event = strings.TrimSpace(frameEvent)
		}
		switch event {
		case "error":
			if bare.kind == "" {
				bare = openAIUnarySSETerminal{kind: event, payload: data}
			}
		case "response.failed":
			selectTerminal(openAIUnarySSETerminal{kind: event, payload: data}, gjson.GetBytes(data, "response.id").String(), end)
		case "response.completed", "response.done", "response.incomplete", "response.cancelled", "response.canceled":
			if response := gjson.GetBytes(data, "response"); response.IsObject() {
				selectTerminal(openAIUnarySSETerminal{kind: event, response: []byte(response.Raw)}, response.Get("id").String(), end)
			}
		}
	}
	observeFrame := func(frame openAICompatSSEFrame) {
		data := strings.TrimSpace(frame.Data)
		if data == "[DONE]" || gjson.Valid(data) {
			observe([]byte(data), frame.EventType, frameEnd)
			return
		}
		// Some upstreams omit the blank separator between JSON data lines.
		// Use wire offsets so even a joined frame cannot leak data after [DONE].
		for remaining := body[frameStart:frameEnd]; remaining != "" && doneEnd == 0; {
			line, rest, _ := strings.Cut(remaining, "\n")
			remaining = rest
			if data, ok := extractOpenAISSEDataLine(strings.TrimSuffix(line, "\r")); ok {
				observe([]byte(strings.TrimSpace(data)), frame.EventType, frameEnd-len(remaining))
			}
		}
	}
	for remaining := body; remaining != "" && doneEnd == 0; {
		line, rest, _ := strings.Cut(remaining, "\n")
		remaining = rest
		frameEnd = len(body) - len(remaining)
		line = strings.TrimSuffix(line, "\r")
		if frame, ok := parser.AddLine(line); ok {
			observeFrame(frame)
		}
		if line == "" {
			frameStart = frameEnd
		}
	}
	if frame, ok := parser.Finish(); ok {
		observeFrame(frame)
	}
	if terminal.kind != "" {
		return body[bodyStart:terminalEnd], terminal
	}
	if doneEnd != 0 {
		body = body[:doneEnd]
	}
	return body, bare
}

func openAIUnarySSEAlreadyCommitted(c *gin.Context) bool {
	return IsResponseCommitted(c) || OpenAICompactKeepaliveAdjustedWrittenSize(c) >= 0
}

func (s *OpenAIGatewayService) handleOpenAIUnarySSETerminalFailure(c *gin.Context, resp *http.Response, account *Account, passthrough bool, terminal openAIUnarySSETerminal, canonicalModel ...string) error {
	message := extractOpenAISSEErrorMessage(terminal.payload)
	// Offer compact fallback before classifying the event as account failover.
	// Keep the original empty message when recognizing a compact failed shell.
	if compactErr := newOpenAICompactFallbackSignal(c, terminal.payload, message); compactErr != nil {
		return compactErr
	}
	// Only the authoritative typed terminal can change account-wide state.
	// As on the streaming path, honor an explicit error mapping first.
	if terminal.kind == "response.failed" && !openAIUnarySSEAlreadyCommitted(c) && isOpenAIStreamAccountAccessState(account, terminal.payload) {
		requestID := strings.TrimSpace(resp.Header.Get("x-request-id"))
		if err := writeOpenAIResponseFailedRule(c, account, passthrough, requestID, terminal.payload, writeChatCompletionsError); err != nil {
			return err
		}
		return s.newOpenAIAccountAccessStateFailover(c.Request.Context(), c, account, http.StatusForbidden, requestID, passthrough)
	}
	if message == "" {
		message = "Upstream returned an invalid non-streaming response"
	}
	if failoverErr := s.nonStreamingTerminalFailureFailover(c, resp, account, passthrough, terminal.kind, terminal.payload, message, canonicalModel...); failoverErr != nil {
		return failoverErr
	}
	if passthrough && isOpenAIContextWindowError(message, terminal.payload) {
		setOpsUpstreamError(c, http.StatusBadGateway, message, "")
		writeOpenAIPassthroughErrorEnvelope(c, http.StatusBadGateway, resp.Header, message)
		return wrapOpenAIContextWindowError(fmt.Errorf("non-streaming openai protocol error: %s", message))
	}
	err := s.writeOpenAINonStreamingProtocolError(resp, c, message)
	if isOpenAIContextWindowError(message, terminal.payload) {
		return wrapOpenAIContextWindowError(err)
	}
	return err
}

// A bare error is not authoritative; only explicit transient evidence warrants
// rotating accounts when it remains the only error at the end of the response.
func openAIUnarySSEBareErrorShouldFailover(payload []byte, message string) bool {
	if openAIStreamFailureStatus(payload, message) == http.StatusTooManyRequests ||
		isOpenAITransientProcessingError(http.StatusBadRequest, message, payload) {
		return true
	}
	message = strings.ToLower(message)
	return strings.Contains(message, "temporary") || strings.Contains(message, "try again") || strings.Contains(message, "please retry")
}
