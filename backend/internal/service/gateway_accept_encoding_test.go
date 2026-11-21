package service

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const acceptEncodingWireHost = "accept-encoding-wire.invalid"

func TestGatewayService_AcceptEncodingOnWire(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, protocol := range []struct {
		name  string
		wire  string
		alpn  string
		useH2 bool
	}{
		{name: "HTTP1", wire: "HTTP/1.1", alpn: "http/1.1"},
		{name: "HTTP2", wire: "HTTP/2.0", alpn: "h2", useH2: true},
	} {
		t.Run(protocol.name, func(t *testing.T) {
			type receivedRequest struct {
				encodings []string
				proto     string
			}
			received := make(chan receivedRequest, 1)
			client := newAcceptEncodingWireClient(t, protocol.useH2, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				received <- receivedRequest{encodings: r.Header.Values("Accept-Encoding"), proto: r.Proto}
				w.WriteHeader(http.StatusNoContent)
			}))

			for _, tc := range []struct {
				name     string
				encoding string
				want     string
			}{
				{name: "gzip", encoding: "gzip", want: "gzip"},
				{name: "multiple encodings", encoding: "gzip, deflate, br", want: "gzip, deflate, br"},
				{name: "identity", encoding: "identity", want: "identity"},
				{name: "omitted", want: "gzip"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					c, _ := gin.CreateTestContext(httptest.NewRecorder())
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
					if tc.encoding != "" {
						c.Request.Header.Set("Accept-Encoding", tc.encoding)
					}
					svc := &GatewayService{cfg: &config.Config{}}
					account := &Account{Platform: PlatformAnthropic, Type: AccountTypeOAuth}
					req, err := svc.buildUpstreamRequest(context.Background(), c, account,
						[]byte(`{"model":"claude-sonnet-4-6","messages":[]}`), "test-token", "oauth", "claude-sonnet-4-6", false, false)
					require.NoError(t, err)
					req.URL.Scheme = "https"
					req.URL.Host = acceptEncodingWireHost
					req.Host = ""

					resp, err := client.Do(req)
					require.NoError(t, err)
					_, readErr := io.Copy(io.Discard, resp.Body)
					closeErr := resp.Body.Close()
					require.NoError(t, readErr)
					require.NoError(t, closeErr)
					require.Equal(t, http.StatusNoContent, resp.StatusCode)
					require.Equal(t, protocol.wire, resp.Proto)
					require.NotNil(t, resp.TLS)
					require.Equal(t, protocol.alpn, resp.TLS.NegotiatedProtocol)
					select {
					case got := <-received:
						require.Equal(t, protocol.wire, got.proto)
						require.Equal(t, []string{tc.want}, got.encodings)
					default:
						t.Fatal("fixture did not observe the request")
					}
				})
			}
		})
	}
}

// Run the real net/http client and server over an in-memory connection, so the
// OAuth request can exercise TLS/ALPN and HTTP framing under OS network denial.
func newAcceptEncodingWireClient(t *testing.T, useH2 bool, handler http.Handler) *http.Client {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		DNSNames:     []string{acceptEncodingWireHost},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, public, private)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	roots := x509.NewCertPool()
	roots.AddCert(cert)

	listener := &acceptEncodingPipeListener{connections: make(chan net.Conn), done: make(chan struct{})}
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(useH2)
	server := &http.Server{
		Handler:           handler,
		Protocols:         protocols,
		ReadHeaderTimeout: 5 * time.Second,
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: private}}},
	}
	serving := make(chan error, 1)
	go func() { serving <- server.ServeTLS(listener, "", "") }()

	transport := &http.Transport{
		DialContext:         listener.dialContext,
		TLSClientConfig:     &tls.Config{RootCAs: roots, NextProtos: []string{"http/1.1"}},
		Protocols:           protocols,
		TLSHandshakeTimeout: 5 * time.Second,
	}
	t.Cleanup(func() {
		transport.CloseIdleConnections()
		closeErr := server.Close()
		_ = listener.Close()
		serveErr := <-serving
		require.NoError(t, closeErr)
		require.ErrorIs(t, serveErr, http.ErrServerClosed)
	})
	return &http.Client{Transport: transport, Timeout: 5 * time.Second}
}

type acceptEncodingPipeListener struct {
	connections chan net.Conn
	done        chan struct{}
	closeOnce   sync.Once
}

func (l *acceptEncodingPipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.connections:
		return conn, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *acceptEncodingPipeListener) Addr() net.Addr { return &net.TCPAddr{} }

func (l *acceptEncodingPipeListener) Close() error {
	l.closeOnce.Do(func() { close(l.done) })
	return nil
}

func (l *acceptEncodingPipeListener) dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	if network != "tcp" || addr != acceptEncodingWireHost+":443" {
		return nil, fmt.Errorf("unexpected fixture dial: %s %s", network, addr)
	}
	client, server := net.Pipe()
	var err error
	select {
	case l.connections <- server:
		return client, nil
	case <-ctx.Done():
		err = ctx.Err()
	case <-l.done:
		err = net.ErrClosed
	}
	_ = client.Close()
	_ = server.Close()
	return nil, err
}
