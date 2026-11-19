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

// inspectOpenAIUnarySSE inspects the already bounded response body. A bare
// error is provisional until a terminal response or [DONE] arrives. Downstream
// reconstruction must not see queued events beyond the selected terminal.
func inspectOpenAIUnarySSE(body string) (string, openAIUnarySSETerminal) {
	var parser openAICompatSSEFrameParser
	var terminal, bare openAIUnarySSETerminal
	var done bool
	observe := func(data []byte, frameEvent string) {
		if terminal.kind != "" || done {
			return
		}
		if string(data) == "[DONE]" {
			done = true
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
			terminal = openAIUnarySSETerminal{kind: event, payload: data}
		case "response.completed", "response.done", "response.incomplete", "response.cancelled", "response.canceled":
			if response := gjson.GetBytes(data, "response"); response.IsObject() {
				terminal = openAIUnarySSETerminal{kind: event, response: []byte(response.Raw)}
			}
		}
	}
	observeFrame := func(frame openAICompatSSEFrame) {
		data := strings.TrimSpace(frame.Data)
		if data == "[DONE]" || gjson.Valid(data) {
			observe([]byte(data), frame.EventType)
			return
		}
		// Some upstreams omit the blank separator between JSON data lines.
		for _, line := range strings.Split(data, "\n") {
			observe([]byte(strings.TrimSpace(line)), frame.EventType)
		}
	}
	for remaining := body; remaining != ""; {
		line, rest, _ := strings.Cut(remaining, "\n")
		remaining = rest
		if frame, ok := parser.AddLine(strings.TrimSuffix(line, "\r")); ok {
			observeFrame(frame)
			if terminal.kind != "" || done {
				body = body[:len(body)-len(remaining)]
				break
			}
		}
	}
	if frame, ok := parser.Finish(); ok {
		observeFrame(frame)
	}
	if terminal.kind == "" {
		terminal = bare
	}
	return body, terminal
}

func openAIUnarySSEAlreadyCommitted(c *gin.Context) bool {
	return IsResponseCommitted(c) || OpenAICompactKeepaliveAdjustedWrittenSize(c) >= 0
}

func (s *OpenAIGatewayService) handleOpenAIUnarySSETerminalFailure(c *gin.Context, resp *http.Response, account *Account, passthrough bool, terminal openAIUnarySSETerminal) error {
	message := extractOpenAISSEErrorMessage(terminal.payload)
	// Offer compact fallback before classifying the event as account failover.
	// Keep the original empty message when recognizing a compact failed shell.
	if compactErr := newOpenAICompactFallbackSignal(c, terminal.payload, message); compactErr != nil {
		return compactErr
	}
	if message == "" {
		message = "Upstream returned an invalid non-streaming response"
	}
	if failoverErr := s.nonStreamingTerminalFailureFailover(c, resp, account, passthrough, terminal.kind, terminal.payload, message); failoverErr != nil {
		return failoverErr
	}
	if passthrough && isOpenAIContextWindowErrorLocal(message, terminal.payload) {
		setOpsUpstreamError(c, http.StatusBadGateway, message, "")
		writeOpenAIPassthroughErrorEnvelope(c, http.StatusBadGateway, resp.Header, message)
		return fmt.Errorf("non-streaming openai protocol error: %s", message)
	}
	return s.writeOpenAINonStreamingProtocolError(resp, c, message)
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
