package repository

import (
	"context"
	"errors"
	"net/url"
	"testing"
	"time"
)

func TestNewUpstreamDialer_BoundedConnect(t *testing.T) {
	dialer := newUpstreamDialer()
	if dialer.Timeout != 10*time.Second {
		t.Fatalf("TCP/DNS connect timeout = %v, want 10s", dialer.Timeout)
	}
	if dialer.KeepAlive != 30*time.Second {
		t.Fatalf("TCP keepalive = %v, want 30s", dialer.KeepAlive)
	}
}

// Canceled contexts exercise the configured dial function without DNS or sockets.
func TestBuildUpstreamTransport_DialContextCancellation(t *testing.T) {
	for _, mode := range []string{
		upstreamProtocolModeDefault,
		upstreamProtocolModeOpenAIH2,
		upstreamProtocolModeOpenAIH1,
		upstreamProtocolModeOpenAIH1Fallback,
	} {
		for _, proxyAddress := range []string{"", "http://proxy.invalid:8080", "https://proxy.invalid:8443", "socks5h://proxy.invalid:1080"} {
			t.Run(mode+"/"+proxyAddress, func(t *testing.T) {
				var proxyURL *url.URL
				if proxyAddress != "" {
					var err error
					proxyURL, err = url.Parse(proxyAddress)
					if err != nil {
						t.Fatal(err)
					}
				}
				settings := http2KeepAliveTestPoolSettings()
				transport, err := buildUpstreamTransport(settings, proxyURL, mode)
				if err != nil {
					t.Fatal(err)
				}
				if transport.DialContext == nil {
					t.Fatal("transport has no bounded context dialer")
				}
				if transport.ResponseHeaderTimeout != settings.responseHeaderTimeout {
					t.Fatal("connect timeout changed the response-header timeout")
				}
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				conn, err := transport.DialContext(ctx, "tcp", "upstream.invalid:443")
				if conn != nil {
					_ = conn.Close()
					t.Fatal("canceled dial returned a connection")
				}
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("dial error = %v, want context cancellation", err)
				}
			})
		}
	}
}
