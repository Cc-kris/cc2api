package service

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

// TestGrokReadBodyWithIdleTimeout_CanceledContext verifies that the idle timeout
// reader respects an already-canceled context and returns the cancellation cause.
func TestGrokReadBodyWithIdleTimeout_CanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	sentinelErr := errors.New("test idle timeout")

	// Create a simple reader that would succeed normally.
	simpleBody := io.NopCloser(strings.NewReader("test data"))

	// Cancel the context before wrapping the body.
	cancel(sentinelErr)

	reader := grokReadBodyWithIdleTimeout(ctx, cancel, simpleBody, 60*time.Second, sentinelErr)

	p := make([]byte, 10)
	_, err := reader.Read(p)

	require.Error(t, err)
	require.Equal(t, sentinelErr, err)
}

// TestGrokReadBodyWithIdleTimeout_NoIntervalReturnsBodyUnwrapped verifies that
// when interval <= 0 or sentinel is nil, the body is returned unwrapped.
func TestGrokReadBodyWithIdleTimeout_NoIntervalReturnsBodyUnwrapped(t *testing.T) {
	t.Run("zero interval", func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)

		body := io.NopCloser(strings.NewReader("test"))
		result := grokReadBodyWithIdleTimeout(ctx, cancel, body, 0, errors.New("test"))

		require.Equal(t, body, result)
	})

	t.Run("nil sentinel", func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)

		body := io.NopCloser(strings.NewReader("test"))
		result := grokReadBodyWithIdleTimeout(ctx, cancel, body, 60*time.Second, nil)

		require.Equal(t, body, result)
	})
}

// TestGrokWSHTTPBridgeReadInterval_DefaultValue verifies that the interval
// helper returns the default 180s when no config or zero config is set.
func TestGrokWSHTTPBridgeReadInterval_DefaultValue(t *testing.T) {
	svc := &OpenAIGatewayService{
		cfg: &config.Config{},
	}

	interval := svc.grokWSHTTPBridgeReadInterval()
	require.Equal(t, 180*time.Second, interval)
}

// TestGrokWSHTTPBridgeReadInterval_ConfiguredValue verifies that the interval
// helper honors a positive configured value.
func TestGrokWSHTTPBridgeReadInterval_ConfiguredValue(t *testing.T) {
	svc := &OpenAIGatewayService{
		cfg: &config.Config{
			Gateway: config.GatewayConfig{
				StreamDataIntervalTimeout: 120,
			},
		},
	}

	interval := svc.grokWSHTTPBridgeReadInterval()
	require.Equal(t, 120*time.Second, interval)
}

// TestGrokWSHTTPBridgeReadInterval_NilService verifies that a nil service
// returns the default safely.
func TestGrokWSHTTPBridgeReadInterval_NilService(t *testing.T) {
	var svc *OpenAIGatewayService
	interval := svc.grokWSHTTPBridgeReadInterval()
	require.Equal(t, 180*time.Second, interval)
}
