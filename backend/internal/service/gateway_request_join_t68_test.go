//go:build unit

package service

import (
	"context"
	"io"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// TestGatewayRequestLongContextSuffixReachesOutboundBody joins the public
// parse with the outbound builder: the model that leaves ParseGatewayRequest
// for Anthropic is the model in the body that buildUpstreamRequest sends.
// No HTTP transport is opened; the built request body is read in-process.
func TestGatewayRequestLongContextSuffixReachesOutboundBody(t *testing.T) {
	const incoming = `{"model":"claude-sonnet-4-6[1m]","messages":[{"role":"user","content":"hi"}]}`

	parsed, err := ParseGatewayRequest([]byte(incoming), domain.PlatformAnthropic)
	require.NoError(t, err)
	require.Equal(t, "claude-sonnet-4-6", parsed.Model)

	svc := &GatewayService{cfg: &config.Config{}}
	account := &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Concurrency: 1}
	req, err := svc.buildUpstreamRequest(context.Background(), nil, account, parsed.Body, "sk-test", "apikey", parsed.Model, false, false)
	require.NoError(t, err)

	outbound, err := io.ReadAll(req.Body)
	require.NoError(t, err)
	require.Equal(t, "claude-sonnet-4-6", gjson.GetBytes(outbound, "model").String())
}

// TestGatewayRequestLongContextSuffixNonAnthropicNegativeControl keeps the
// literal suffix for neighboring platforms, both in the parse result and in
// the body that the Anthropic outbound builder receives from that parse.
func TestGatewayRequestLongContextSuffixNonAnthropicNegativeControl(t *testing.T) {
	const incoming = `{"model":"claude-sonnet-4-6[1m]","messages":[{"role":"user","content":"hi"}]}`

	for _, platform := range []string{domain.PlatformOpenAI, domain.PlatformGrok, domain.PlatformGemini} {
		parsed, err := ParseGatewayRequest([]byte(incoming), platform)
		require.NoError(t, err, platform)
		require.Equal(t, "claude-sonnet-4-6[1m]", parsed.Model, platform)
		require.Equal(t, "claude-sonnet-4-6[1m]", gjson.GetBytes(parsed.Body, "model").String(), platform)
	}
}
