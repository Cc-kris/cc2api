package service

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

// TestOpenAIWSPrewarm_ErrorEventReturnsTypedFallbackWithoutPrewarmedMark pins the
// generate=false prewarm read branch for an upstream `error` event. The prewarm must
// stop at that event, return a typed fallback whose reason reflects the classified
// error, and must not mark the connection prewarmed. Only the single generate=false
// write may reach the in-memory conn.
func TestOpenAIWSPrewarm_ErrorEventReturnsTypedFallbackWithoutPrewarmedMark(t *testing.T) {
	cases := []struct {
		name       string
		event      string
		wantReason string
	}{
		{
			name:       "classified_connection_limit",
			event:      `{"type":"error","error":{"code":"websocket_connection_limit_reached","type":"invalid_request_error","message":"limit reached"}}`,
			wantReason: "prewarm_ws_connection_limit_reached",
		},
		{
			name:       "unclassified_event_error",
			event:      `{"type":"error","error":{"code":"odd_code","type":"invalid_request_error","message":"unexpected"}}`,
			wantReason: "prewarm_error_event",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.Gateway.OpenAIWS.PrewarmGenerateEnabled = true
			cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 5
			cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

			svc := &OpenAIGatewayService{
				cfg:           cfg,
				toolCorrector: NewCodexToolCorrector(),
			}
			account := &Account{
				ID:          603,
				Name:        "openai-prewarm-error-event",
				Platform:    PlatformOpenAI,
				Type:        AccountTypeAPIKey,
				Status:      StatusActive,
				Schedulable: true,
			}
			capture := &openAIWSCaptureConn{events: [][]byte{[]byte(tc.event)}}
			conn := newOpenAIWSConn("prewarm_error_event_conn", account.ID, capture, nil)
			lease := &openAIWSConnLease{accountID: account.ID, conn: conn}

			err := svc.performOpenAIWSGeneratePrewarm(
				context.Background(),
				lease,
				OpenAIWSProtocolDecision{Transport: OpenAIUpstreamTransportResponsesWebsocketV2},
				map[string]any{"type": "response.create", "model": "gpt-5.1"},
				"",
				map[string]any{"model": "gpt-5.1"},
				account,
				nil,
				0,
			)

			require.Error(t, err)
			var fallback *openAIWSFallbackError
			require.ErrorAs(t, err, &fallback)
			require.Equal(t, tc.wantReason, fallback.Reason)
			require.False(t, lease.IsPrewarmed(), "an error event must not mark the conn prewarmed")
			require.Len(t, capture.writes, 1, "only the generate=false prewarm write may be sent")
			require.Contains(t, requestToJSONString(capture.writes[0]), `"generate":false`)
		})
	}
}
