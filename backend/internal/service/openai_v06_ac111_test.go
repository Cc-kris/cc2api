package service

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/stretchr/testify/require"
)

func TestV06AC111ConfiguredOutputFloorAndCompletionPrecedence(t *testing.T) {
	minimum := 16
	legacy, completion, zero := 100, 2, 0
	cfg := &config.Config{}
	cfg.Gateway.MinOutputTokens = minimum
	chat := &apicompat.ChatCompletionsRequest{Model: "fixture-model", MaxTokens: &legacy, MaxCompletionTokens: &completion}
	converted, err := chatCompletionsToResponses(cfg, chat)
	require.NoError(t, err)
	require.Equal(t, &minimum, converted.MaxOutputTokens)
	converted, err = chatCompletionsToResponses(nil, chat)
	require.NoError(t, err)
	require.Equal(t, 128, *converted.MaxOutputTokens)
	chat.MaxCompletionTokens = &zero
	converted, err = chatCompletionsToResponses(cfg, chat)
	require.NoError(t, err)
	require.Nil(t, converted.MaxOutputTokens)
	chat.MaxCompletionTokens = nil
	converted, err = chatCompletionsToResponses(cfg, chat)
	require.NoError(t, err)
	require.Equal(t, &legacy, converted.MaxOutputTokens)
}

func TestV06AC111ResponsesSessionHashFallsBackOnlyWithoutMessageText(t *testing.T) {
	svc := &GatewayService{}
	hash := func(request string) string {
		parsed, err := ParseGatewayRequest([]byte(request), "responses")
		require.NoError(t, err)
		return svc.GenerateSessionHash(parsed)
	}
	withText := hash(`{"messages":[{"role":"user","content":"anchor"}],"input":"ignored"}`)
	require.NotEmpty(t, withText)
	require.Equal(t, withText, hash(`{"messages":[{"role":"user","content":"anchor"}]}`))
	require.Equal(t, withText, hash(`{"messages":[{"role":"user","content":"anchor"}],"input":"another ignored value"}`))
	fallback := hash(`{"messages":[{"role":"user","content":[{"type":"image"}]}],"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"input anchor"}]}]}`)
	require.NotEmpty(t, fallback)
	require.Equal(t, fallback, hash(`{"input":"input anchor"}`))
	require.NotEqual(t, fallback, hash(`{"input":"other anchor"}`))
}
