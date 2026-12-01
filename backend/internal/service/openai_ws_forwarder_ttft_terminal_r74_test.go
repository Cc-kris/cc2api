package service

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// V06-R74 TTFT coverage through the real forwarder. The upstream is the in-memory
// capture dialer from newOpenAIWSFirstTokenTestService; no listener is opened.
// Cases extend TestOpenAIGatewayService_Forward_WSv2_FirstTokenByTerminalAndDelta
// with response.done-only terminals and non-token events that precede the terminal.
func TestOpenAIGatewayService_Forward_WSv2_FirstTokenTerminalDoneAndNonTokenEvents_R74(t *testing.T) {
	const doneTerminal = `{"type":"response.done","response":{"id":"resp_r74_done","model":"gpt-5.1","usage":{"input_tokens":2,"output_tokens":1}}}`
	const completedTerminal = `{"type":"response.completed","response":{"id":"resp_r74_completed","model":"gpt-5.1","usage":{"input_tokens":2,"output_tokens":1}}}`
	// Upstream reuses one response id across created/in_progress and the terminal event;
	// RequestID is the first id seen, so the prefix must carry the terminal's id.
	nonTokenPrefix := func(responseID string) [][]byte {
		return [][]byte{
			[]byte(`{"type":"response.created","response":{"id":"` + responseID + `","model":"gpt-5.1"}}`),
			[]byte(`{"type":"response.in_progress","response":{"id":"` + responseID + `","model":"gpt-5.1"}}`),
			[]byte(`{"type":"response.output_item.added","item":{"type":"message","id":"msg_r74"}}`),
			[]byte(`{"type":"response.output_item.done","item":{"type":"message","id":"msg_r74"}}`),
		}
	}

	cases := []struct {
		name         string
		stream       bool
		events       [][]byte
		responseID   string
		terminalType string
		wantFirst    bool
	}{
		{
			name:         "response_done_only_non_stream",
			stream:       false,
			events:       [][]byte{[]byte(doneTerminal)},
			responseID:   "resp_r74_done",
			terminalType: "response.done",
			wantFirst:    false,
		},
		{
			name:         "response_done_only_stream",
			stream:       true,
			events:       [][]byte{[]byte(doneTerminal)},
			responseID:   "resp_r74_done",
			terminalType: "response.done",
			wantFirst:    false,
		},
		{
			name:         "non_token_events_then_completed_non_stream",
			stream:       false,
			events:       append(nonTokenPrefix("resp_r74_completed"), []byte(completedTerminal)),
			responseID:   "resp_r74_completed",
			terminalType: "response.completed",
			wantFirst:    false,
		},
		{
			name:         "non_token_events_then_completed_stream",
			stream:       true,
			events:       append(nonTokenPrefix("resp_r74_completed"), []byte(completedTerminal)),
			responseID:   "resp_r74_completed",
			terminalType: "response.completed",
			wantFirst:    false,
		},
		{
			name:         "non_token_events_then_done_stream",
			stream:       true,
			events:       append(nonTokenPrefix("resp_r74_done"), []byte(doneTerminal)),
			responseID:   "resp_r74_done",
			terminalType: "response.done",
			wantFirst:    false,
		},
		{
			name:   "text_delta_then_response_done_stream",
			stream: true,
			events: [][]byte{
				[]byte(`{"type":"response.output_text.delta","delta":"hi"}`),
				[]byte(doneTerminal),
			},
			responseID:   "resp_r74_done",
			terminalType: "response.done",
			wantFirst:    true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, account, c, rec := newOpenAIWSFirstTokenTestService(t, tc.events)

			body := []byte(`{"model":"gpt-5.1","stream":` + map[bool]string{true: "true", false: "false"}[tc.stream] + `,"input":[{"type":"input_text","text":"hello"}]}`)
			result, err := svc.Forward(context.Background(), c, account, body)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, tc.responseID, result.RequestID)
			require.Equal(t, 2, result.Usage.InputTokens, "usage must be retained")
			require.Equal(t, 1, result.Usage.OutputTokens, "usage must be retained")
			if tc.wantFirst {
				require.NotNil(t, result.FirstTokenMs, "a text delta must set first-token latency")
			} else {
				require.Nil(t, result.FirstTokenMs, "terminal or non-token events must not set first-token latency")
			}
			if tc.stream {
				require.Equal(t, 1, strings.Count(rec.Body.String(), tc.terminalType), "streaming must emit exactly one terminal event")
			}
		})
	}
}
