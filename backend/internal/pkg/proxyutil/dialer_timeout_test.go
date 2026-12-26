package proxyutil

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"
)

func TestSOCKS5ForwardDialer_BoundedConnect(t *testing.T) {
	if socks5ForwardDialer.Timeout != 10*time.Second {
		t.Fatalf("SOCKS5 proxy connect timeout = %v, want 10s", socks5ForwardDialer.Timeout)
	}
	if socks5ForwardDialer.KeepAlive != 30*time.Second {
		t.Fatalf("SOCKS5 proxy keepalive = %v, want 30s", socks5ForwardDialer.KeepAlive)
	}
}

func TestSOCKS5Transport_CanceledDialWithoutNetwork(t *testing.T) {
	for _, scheme := range []string{"socks5", "socks5h"} {
		t.Run(scheme, func(t *testing.T) {
			transport := &http.Transport{}
			proxyURL := &url.URL{Scheme: scheme, Host: "proxy.invalid:1080"}
			if err := ConfigureTransportProxy(transport, proxyURL); err != nil {
				t.Fatal(err)
			}
			if transport.DialContext == nil {
				t.Fatal("SOCKS5 transport has no context dialer")
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			conn, err := transport.DialContext(ctx, "tcp", "upstream.invalid:443")
			if conn != nil {
				_ = conn.Close()
				t.Fatal("canceled SOCKS5 dial returned a connection")
			}
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("SOCKS5 dial error = %v, want context cancellation", err)
			}
		})
	}
}
