package repository

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2"
)

// 端到端补充（V02-AC40）：98027cdde 的测试只看字段；这里真连一次 TLS 服务端，
// 确认 openai_h2 协商出 h2（直连和 HTTP CONNECT 代理两种）、h1_fallback 不受影响、
// 连接空闲后客户端真的发出 PING。

const (
	h2FixtureTarget = "example.com:443" // covered by httptest's certificate
	h2FixtureProxy  = "h2-proxy.invalid:80"
)

type h2PipeAddr string

func (a h2PipeAddr) Network() string { return "pipe" }
func (a h2PipeAddr) String() string  { return string(a) }

type h2PipeListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func (l *h2PipeListener) Addr() net.Addr { return h2PipeAddr(h2FixtureTarget) }

func (l *h2PipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *h2PipeListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *h2PipeListener) dispatch(ctx context.Context, server net.Conn) error {
	select {
	case l.conns <- server:
		return nil
	case <-l.done:
		return net.ErrClosed
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *h2PipeListener) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	if network != "tcp" || addr != h2FixtureTarget {
		return nil, fmt.Errorf("unexpected H2 fixture dial: %s %s", network, addr)
	}
	client, server := net.Pipe()
	if err := l.dispatch(ctx, server); err != nil {
		_ = client.Close()
		_ = server.Close()
		return nil, err
	}
	return client, nil
}

func newH2TestServer(t *testing.T) (*httptest.Server, *h2PipeListener) {
	t.Helper()
	ln := &h2PipeListener{conns: make(chan net.Conn), done: make(chan struct{})}
	srv := &httptest.Server{
		Listener: ln,
		Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, r.Proto)
		})},
		EnableHTTP2: true,
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, ln
}

func trustTestServer(tr *http.Transport, srv *httptest.Server) {
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = &tls.Config{}
	}
	tr.TLSClientConfig.RootCAs = pool
}

// proxyDial consumes a real CONNECT preamble before handing the accepted pipe
// to the TLS server. A direct dial in the proxy case cannot succeed.
func (l *h2PipeListener) proxyDial(connects *atomic.Int32) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if network != "tcp" || addr != h2FixtureProxy {
			return nil, fmt.Errorf("unexpected CONNECT fixture dial: %s %s", network, addr)
		}
		client, server := net.Pipe()
		go func() {
			handedOff := false
			defer func() {
				if !handedOff {
					_ = server.Close()
				}
			}()
			_ = server.SetDeadline(time.Now().Add(5 * time.Second))
			r := bufio.NewReader(server)
			req, err := http.ReadRequest(r)
			if err != nil || req.Method != http.MethodConnect || req.Host != h2FixtureTarget || r.Buffered() != 0 {
				return
			}
			connects.Add(1)
			if _, err := io.WriteString(server, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
				return
			}
			_ = server.SetDeadline(time.Time{})
			handedOff = l.dispatch(ctx, server) == nil
		}()
		return client, nil
	}
}

func getProto(t *testing.T, tr *http.Transport, target string) (int, string) {
	t.Helper()
	client := &http.Client{Transport: tr, Timeout: 10 * time.Second}
	resp, err := client.Get(target)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.ProtoMajor, string(body)
}

func TestBuildUpstreamTransport_OpenAIH2_NegotiatesH2(t *testing.T) {
	srv, ln := newH2TestServer(t)

	t.Run("direct", func(t *testing.T) {
		tr, err := buildUpstreamTransport(http2KeepAliveTestPoolSettings(), nil, upstreamProtocolModeOpenAIH2)
		require.NoError(t, err)
		tr.DialContext = ln.dial
		trustTestServer(tr, srv)
		defer tr.CloseIdleConnections()

		major, serverProto := getProto(t, tr, srv.URL)
		require.Equal(t, 2, major)
		require.Equal(t, "HTTP/2.0", serverProto)
	})

	t.Run("http_connect_proxy", func(t *testing.T) {
		proxyURL := &url.URL{Scheme: "http", Host: h2FixtureProxy}
		var connects atomic.Int32
		tr, err := buildUpstreamTransport(http2KeepAliveTestPoolSettings(), proxyURL, upstreamProtocolModeOpenAIH2)
		require.NoError(t, err)
		tr.DialContext = ln.proxyDial(&connects)
		trustTestServer(tr, srv)
		defer tr.CloseIdleConnections()

		major, serverProto := getProto(t, tr, srv.URL)
		require.Equal(t, 2, major)
		require.Equal(t, "HTTP/2.0", serverProto)
		require.EqualValues(t, 1, connects.Load(), "请求必须经过 HTTP 代理")
	})
}

// openai_h1_fallback（本地 HTTP/2 代理回退）不经过 http2.ConfigureTransports，仍走 HTTP/1.1。
func TestBuildUpstreamTransport_OpenAIH1Fallback_UnaffectedByKeepAlive(t *testing.T) {
	srv, ln := newH2TestServer(t)
	tr, err := buildUpstreamTransport(http2KeepAliveTestPoolSettings(), nil, upstreamProtocolModeOpenAIH1Fallback)
	require.NoError(t, err)
	require.Nil(t, tr.Protocols)
	require.Empty(t, tr.TLSNextProto)
	tr.DialContext = ln.dial
	trustTestServer(tr, srv)
	defer tr.CloseIdleConnections()

	major, _ := getProto(t, tr, srv.URL)
	require.Equal(t, 1, major)
}

// frameSniffConn 解析服务端读到的 HTTP/2 明文帧（TLS 之上），记录收到的 PING。
type frameSniffConn struct {
	net.Conn
	mu       sync.Mutex
	buf      []byte
	preface  bool
	pingSeen chan struct{}
	once     sync.Once
}

func (c *frameSniffConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.observe(p[:n])
	}
	return n, err
}

func (c *frameSniffConn) observe(data []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.buf = append(c.buf, data...)
	if !c.preface {
		if len(c.buf) < len(http2.ClientPreface) {
			return
		}
		c.buf = c.buf[len(http2.ClientPreface):]
		c.preface = true
	}
	for len(c.buf) >= 9 {
		length := int(c.buf[0])<<16 | int(c.buf[1])<<8 | int(c.buf[2])
		if len(c.buf) < 9+length {
			return
		}
		frameType := http2.FrameType(c.buf[3])
		flags := http2.Flags(c.buf[4])
		if frameType == http2.FramePing && !flags.Has(http2.FlagPingAck) {
			c.once.Do(func() { close(c.pingSeen) })
		}
		c.buf = c.buf[9+length:]
	}
}

// 连接空闲 ReadIdleTimeout 后客户端主动发 PING：确认 enableOpenAIHTTP2KeepAlive
// 返回的 *http2.Transport 上设的超时在 Go 1.26（旧实现）和 Go 1.27（RegisterProtocol）
// 两种实现下都真正生效。测试里把 ReadIdleTimeout 调成 200ms。
func TestEnableOpenAIHTTP2KeepAlive_SendsPingOnIdleConnection(t *testing.T) {
	cert, _ := newH2TestServer(t)
	tlsConfig := &tls.Config{Certificates: cert.TLS.Certificates, NextProtos: []string{http2.NextProtoTLS}}
	client, server := net.Pipe()
	done := make(chan struct{})
	sniff := make(chan *frameSniffConn, 1)
	t.Cleanup(func() {
		_ = client.Close()
		_ = server.Close()
		<-done
	})
	go func() {
		defer close(done)
		defer server.Close()
		tlsConn := tls.Server(server, tlsConfig)
		if err := tlsConn.Handshake(); err != nil {
			return
		}
		wrapped := &frameSniffConn{Conn: tlsConn, pingSeen: make(chan struct{})}
		sniff <- wrapped
		(&http2.Server{}).ServeConn(wrapped, &http2.ServeConnOpts{ //nolint:staticcheck // SA1019: e2e test drives the x/net http2 server/transport that the helper configures
			Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, "ok")
			}),
		})
	}()

	var dialed atomic.Bool
	tr := &http.Transport{ForceAttemptHTTP2: true, DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if network != "tcp" || addr != h2FixtureTarget || !dialed.CompareAndSwap(false, true) {
			return nil, fmt.Errorf("unexpected idle-PING fixture dial: %s %s", network, addr)
		}
		return client, nil
	}}
	h2, err := enableOpenAIHTTP2KeepAlive(tr)
	require.NoError(t, err)
	require.Equal(t, 15*time.Second, h2.ReadIdleTimeout) //nolint:staticcheck // SA1019: e2e test drives the x/net http2 server/transport that the helper configures
	require.Equal(t, 15*time.Second, h2.PingTimeout)     //nolint:staticcheck // SA1019: e2e test drives the x/net http2 server/transport that the helper configures
	h2.ReadIdleTimeout = 200 * time.Millisecond          //nolint:staticcheck // SA1019: e2e test drives the x/net http2 server/transport that the helper configures
	h2.PingTimeout = time.Second                         //nolint:staticcheck // SA1019: e2e test drives the x/net http2 server/transport that the helper configures
	trustTestServer(tr, cert)
	defer tr.CloseIdleConnections()

	major, body := getProto(t, tr, cert.URL)
	require.Equal(t, 2, major)
	require.Equal(t, "ok", body)

	var conn *frameSniffConn
	select {
	case conn = <-sniff:
	case <-time.After(5 * time.Second):
		t.Fatal("server never accepted the connection")
	}
	select {
	case <-conn.pingSeen:
	case <-time.After(5 * time.Second):
		t.Fatal("client did not send an HTTP/2 PING on the idle connection")
	}
}
