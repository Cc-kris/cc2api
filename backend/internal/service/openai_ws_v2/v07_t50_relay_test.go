package openai_ws_v2

import (
	"context"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
)

// V07-T50: per-turn usage rules and bare-error deferral in the WS v2 relay.

func TestV07T50RelayUsageTerminalRules(t *testing.T) {
	state := &relayState{}
	progressive := []byte(`{"type":"response.in_progress","response":{"usage":{"input_tokens":17,"output_tokens":5}}}`)
	parseUsageAndAccumulate(state, progressive, "response.in_progress", nil)
	require.Equal(t, Usage{InputTokens: 17, OutputTokens: 5}, state.turnUsage)

	zeroTerminal := []byte(`{"type":"response.completed","response":{"usage":{"input_tokens":0,"output_tokens":0}}}`)
	parseUsageAndAccumulate(state, zeroTerminal, "response.completed", nil)
	require.Equal(t, Usage{InputTokens: 17, OutputTokens: 5}, state.turnUsage, "zero terminal must not erase progressive usage")

	realTerminal := []byte(`{"type":"response.completed","response":{"usage":{"input_tokens":2,"output_tokens":1}}}`)
	parseUsageAndAccumulate(state, realTerminal, "response.completed", nil)
	require.Equal(t, Usage{InputTokens: 2, OutputTokens: 1}, state.turnUsage, "terminal with tokens is authoritative")

	require.Equal(t, Usage{InputTokens: 2, OutputTokens: 1}, finalizeRelayTurnUsage(state))
	require.Equal(t, Usage{InputTokens: 2, OutputTokens: 1}, state.usage)
	require.Equal(t, Usage{}, state.turnUsage)
}

func TestV07T50RelayBareErrorDefersUntilAuthoritativeFailed(t *testing.T) {
	now := time.Unix(100, 0)
	state := &relayState{}
	bare := []byte(`{"type":"error","response":{"id":"resp_bare","error":{"code":"server_error","message":"transient"}}}`)
	observed := observeUpstreamMessage(state, bare, now, func() time.Time { return now }, nil)
	require.False(t, observed.terminal)
	require.NotNil(t, state.pendingBareError)

	failed := []byte(`{"type":"response.failed","response":{"id":"resp_bare","usage":{"input_tokens":9,"output_tokens":3}}}`)
	finalized := observeUpstreamMessage(state, failed, now, func() time.Time { return now }, nil)
	require.True(t, finalized.terminal)
	require.Equal(t, "response.failed", finalized.eventType)
	require.Equal(t, Usage{InputTokens: 9, OutputTokens: 3}, finalized.usage)
	require.Equal(t, Usage{InputTokens: 9, OutputTokens: 3}, state.usage)
	require.Nil(t, state.pendingBareError)
}

func TestV07T50RelayBareErrorOnlyFinalizesOnce(t *testing.T) {
	now := time.Unix(100, 0)
	state := &relayState{}
	bare := []byte(`{"type":"error","response":{"id":"resp_bare","usage":{"input_tokens":4,"output_tokens":2}}}`)
	observeUpstreamMessage(state, bare, now, func() time.Time { return now }, nil)

	finalized := finalizePendingBareError(state, now)
	require.True(t, finalized.terminal)
	require.Equal(t, "error", finalized.eventType)
	require.Equal(t, Usage{InputTokens: 4, OutputTokens: 2}, finalized.usage)
	require.Nil(t, state.pendingBareError)

	require.Equal(t, observedUpstreamEvent{}, finalizePendingBareError(state, now))
	require.Equal(t, Usage{InputTokens: 4, OutputTokens: 2}, state.usage, "must not bill the same turn twice")
}

func TestV07T50RelayBareErrorEmitsSingleTurnComplete(t *testing.T) {
	upstream := newPassthroughTestFrameConn([]passthroughTestFrame{
		{msgType: coderws.MessageText, payload: []byte(`{"type":"error","response":{"id":"resp_bare","usage":{"input_tokens":4,"output_tokens":2}}}`)},
	}, true)
	client := newPassthroughTestFrameConn(nil, false)
	defer func() { _ = client.Close() }()

	var turns []RelayTurnResult
	result, exit := Relay(context.Background(), client, upstream, []byte(`{"type":"response.create","model":"gpt-5"}`), RelayOptions{
		WriteTimeout: time.Second,
		IdleTimeout:  time.Second,
		OnTurnComplete: func(turn RelayTurnResult) {
			turns = append(turns, turn)
		},
	})
	require.Nil(t, exit)
	require.Len(t, turns, 1)
	require.Equal(t, "error", turns[0].TerminalEventType)
	require.Equal(t, "resp_bare", turns[0].RequestID)
	require.Equal(t, Usage{InputTokens: 4, OutputTokens: 2}, turns[0].Usage)
	require.Equal(t, Usage{InputTokens: 4, OutputTokens: 2}, result.Usage)
}
