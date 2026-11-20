package service

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOpenAIGatewayService_Forward_WSv2_MalformedBeforeOutputTypedFallbackNoBytes(t *testing.T) {
	events := [][]byte{[]byte(`{"type":"response.output_text.delta","delta":"incomplete-fixture"`)}
	svc, account, c, rec := newOpenAIWSFirstTokenTestService(t, events)

	body := []byte(`{"model":"gpt-5.1","stream":true,"input":[{"type":"input_text","text":"hello"}]}`)
	result, err := svc.Forward(context.Background(), c, account, body)
	require.Nil(t, result)
	var fallbackErr *openAIWSFallbackError
	require.ErrorAs(t, err, &fallbackErr)
	require.Equal(t, "invalid_event_json", fallbackErr.Reason)
	require.False(t, c.Writer.Written())
	require.Empty(t, rec.Body.String())
}

// After output, only the HTTP handler owns the failure terminal. At this seam
// the service preserves the delta and returns a non-fallback error.
func TestOpenAIGatewayService_Forward_WSv2_MalformedAfterOutputPlainErrorNoSuccess(t *testing.T) {
	events := [][]byte{
		[]byte(`{"type":"response.output_text.delta","delta":"hi"}`),
		[]byte(`{"type":"response.output_text.delta","delta":"incomplete-fixture"`),
	}
	svc, account, c, rec := newOpenAIWSFirstTokenTestService(t, events)

	body := []byte(`{"model":"gpt-5.1","stream":true,"input":[{"type":"input_text","text":"hello"}]}`)
	_, err := svc.Forward(context.Background(), c, account, body)
	require.Error(t, err)
	var fallbackErr *openAIWSFallbackError
	require.NotErrorAs(t, err, &fallbackErr)
	require.True(t, c.Writer.Written())
	out := rec.Body.String()
	require.Equal(t, 1, strings.Count(out, `"delta":"hi"`))
	require.NotContains(t, out, "incomplete-fixture")
	require.NotContains(t, out, "response.completed")
	require.NotContains(t, out, "response.failed")
}
