//go:build integration

package service

import "testing"

// Preserve the real TCP disconnect case separately from the offline test that
// injects ECONNRESET. The TCP case requires permission to listen on loopback.
func TestOpenAIGatewayService_ProxyResponsesWebSocketFromClient_TCPClientDisconnectStillDrainsUpstream(t *testing.T) {
	testOpenAIWSIngressClientDisconnectStillDrainsUpstream(t, true)
}
