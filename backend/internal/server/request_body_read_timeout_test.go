//go:build unit

package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const testBodyReadTimeout = 300 * time.Millisecond

// bodyKindHandler reads the body through the shared gateway reader and reports
// the classified failure kind and status.
func bodyKindHandler(kinds chan<- string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := pkghttputil.ReadRequestBodyWithPrealloc(r)
		if err != nil {
			failure := pkghttputil.DescribeRequestBodyReadFailure(r, err)
			if kinds != nil {
				kinds <- failure.Kind
			}
			w.Header().Set("X-Body-Error", failure.Kind)
			w.WriteHeader(failure.Status)
			return
		}
		_, _ = io.WriteString(w, strconv.Itoa(len(body)))
	})
}

func newBodyReadTimeoutTestServer(t *testing.T, h http.Handler, h2c bool) (*httptest.Server, *http.Client) {
	t.Helper()
	ts := httptest.NewUnstartedServer(pkghttputil.WithBodyReadTimeout(h, testBodyReadTimeout))
	transport := &http.Transport{}
	if h2c {
		protocols := new(http.Protocols)
		protocols.SetHTTP1(true)
		protocols.SetUnencryptedHTTP2(true)
		ts.Config.Protocols = protocols
		clientProtocols := new(http.Protocols)
		clientProtocols.SetUnencryptedHTTP2(true)
		transport.Protocols = clientProtocols
	}
	ts.Start()
	t.Cleanup(ts.Close)
	t.Cleanup(transport.CloseIdleConnections)
	return ts, &http.Client{Transport: transport, Timeout: 10 * time.Second}
}

func serveBodyReadTimeoutTCPServer(t *testing.T, srv *http.Server) (string, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = srv.Serve(ln) }()
	return ln.Addr().String(), func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		_ = ln.Close()
	}
}

// A stalled upload is classified as a read timeout (408) over both protocols.
// On HTTP/1 the deadline also cancels the request context; the timeout must
// still win over the client-disconnect classification.
func TestBodyReadTimeoutClassifiedAsTimeout(t *testing.T) {
	for _, h2c := range []bool{false, true} {
		name := "http1"
		if h2c {
			name = "h2c"
		}
		t.Run(name, func(t *testing.T) {
			ts, client := newBodyReadTimeoutTestServer(t, bodyKindHandler(nil), h2c)
			pr, pw := io.Pipe()
			defer func() { _ = pw.Close() }()
			go func() { _, _ = pw.Write([]byte(`{"model":"x","messages":[`)) }()
			req, err := http.NewRequest(http.MethodPost, ts.URL, pr)
			require.NoError(t, err)
			req.ContentLength = 1 << 20

			start := time.Now()
			resp, err := client.Do(req)
			require.NoError(t, err)
			defer func() { _ = resp.Body.Close() }()

			require.Equal(t, http.StatusRequestTimeout, resp.StatusCode)
			require.Equal(t, pkghttputil.RequestBodyReadErrorTimeout, resp.Header.Get("X-Body-Error"))
			elapsed := time.Since(start)
			require.GreaterOrEqual(t, elapsed, testBodyReadTimeout)
			require.Less(t, elapsed, 5*time.Second)
		})
	}
}

// Slow uploads that continuously send bytes must succeed even when total upload
// time exceeds the per-read timeout, over both HTTP/1 and h2c.
func TestBodyReadTimeoutAllowsSlowProgressingUpload(t *testing.T) {
	for _, h2c := range []bool{false, true} {
		name := "http1"
		if h2c {
			name = "h2c"
		}
		t.Run(name, func(t *testing.T) {
			ts, client := newBodyReadTimeoutTestServer(t, bodyKindHandler(nil), h2c)
			const total, pieces = 64 << 10, 6
			pr, pw := io.Pipe()
			go func() {
				defer func() { _ = pw.Close() }()
				chunk := bytes.Repeat([]byte("x"), total/pieces)
				for i := 0; i < pieces; i++ {
					if i > 0 {
						time.Sleep(testBodyReadTimeout / 3)
					}
					if _, err := pw.Write(chunk); err != nil {
						return
					}
				}
				if rem := total - (total/pieces)*pieces; rem > 0 {
					_, _ = pw.Write(bytes.Repeat([]byte("x"), rem))
				}
			}()
			req, err := http.NewRequest(http.MethodPost, ts.URL, pr)
			require.NoError(t, err)
			req.ContentLength = total

			start := time.Now()
			resp, err := client.Do(req)
			require.NoError(t, err)
			defer func() { _ = resp.Body.Close() }()
			got, _ := io.ReadAll(resp.Body)

			require.Equal(t, http.StatusOK, resp.StatusCode, resp.Header.Get("X-Body-Error"))
			require.Equal(t, strconv.Itoa(total), string(got))
			require.Greater(t, time.Since(start), testBodyReadTimeout)
			if h2c {
				require.Equal(t, 2, resp.ProtoMajor)
			}
		})
	}
}

// A client that disconnects mid-upload is still classified as a disconnect,
// using the real net/http error and context behavior.
func TestBodyReadClassifiesHTTP1ClientDisconnect(t *testing.T) {
	kinds := make(chan string, 1)
	ts, _ := newBodyReadTimeoutTestServer(t, bodyKindHandler(kinds), false)
	conn, err := net.DialTimeout("tcp", ts.Listener.Addr().String(), time.Second)
	require.NoError(t, err)
	_, err = io.WriteString(conn, "POST / HTTP/1.1\r\nHost: test\r\nContent-Length: 1000\r\n\r\nabc")
	require.NoError(t, err)
	time.Sleep(50 * time.Millisecond)
	require.NoError(t, conn.Close())

	select {
	case kind := <-kinds:
		require.Equal(t, pkghttputil.RequestBodyReadErrorClientDisconnect, kind)
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not observe the disconnect")
	}
}

// End to end over a real HTTP/1 connection: a stalled Anthropic /v1/messages
// upload is answered with an Anthropic-format 408 after the configured body
// read timeout instead of an empty 499 or a generic 400.
func TestHTTPServerBodyReadTimeoutAnthropicMessages(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	groupID := int64(1)
	r.POST("/v1/messages", func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 1, UserID: 1, GroupID: &groupID})
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1, Concurrency: 1})
		c.Next()
	}, (&handler.GatewayHandler{}).Messages)
	cfg := ingressTestConfig()
	cfg.Server.MaxRequestBodySize = 0
	cfg.Gateway.MaxBodySize = 0
	cfg.Gateway.RequestBodyReadTimeoutSeconds = 1
	addr, stop := serveBodyReadTimeoutTCPServer(t, ProvideHTTPServer(cfg, r))
	defer stop()

	conn, err := net.DialTimeout("tcp", addr, time.Second)
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	partial := `{"model":"claude-sonnet-4-5","max_tokens":1,"messages":[`
	_, err = io.WriteString(conn, "POST /v1/messages HTTP/1.1\r\nHost: test\r\nContent-Type: application/json\r\nContent-Length: 1048576\r\n\r\n"+partial)
	require.NoError(t, err)

	start := time.Now()
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, nil)
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	require.Equal(t, http.StatusRequestTimeout, resp.StatusCode)
	elapsed := time.Since(start)
	require.GreaterOrEqual(t, elapsed, 900*time.Millisecond)
	require.Less(t, elapsed, 5*time.Second)
	var payload struct {
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(body, &payload))
	require.Equal(t, "invalid_request_error", payload.Error.Type)
	require.Equal(t, "Timed out reading request body", payload.Error.Message)
	require.True(t, resp.Close, "connection with an unread body must not be reused")
}

// Verify ProvideHTTPServer enforces RequestBodyReadTimeoutSeconds on h2c streams
// when H2C is enabled.
func TestHTTPServerBodyReadTimeoutH2CEnabled(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	groupID := int64(1)
	r.POST("/v1/messages", func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 1, UserID: 1, GroupID: &groupID})
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1, Concurrency: 1})
		c.Next()
	}, (&handler.GatewayHandler{}).Messages)
	cfg := ingressTestConfig()
	cfg.Server.MaxRequestBodySize = 0
	cfg.Gateway.MaxBodySize = 0
	cfg.Gateway.RequestBodyReadTimeoutSeconds = 1
	cfg.Server.H2C.Enabled = true
	cfg.Server.H2C.MaxConcurrentStreams = 50
	cfg.Server.H2C.IdleTimeout = 75
	cfg.Server.H2C.MaxReadFrameSize = 1 << 20
	cfg.Server.H2C.MaxUploadBufferPerConnection = 2 << 20
	cfg.Server.H2C.MaxUploadBufferPerStream = 512 << 10
	addr, stop := serveBodyReadTimeoutTCPServer(t, ProvideHTTPServer(cfg, r))
	defer stop()

	clientProtocols := new(http.Protocols)
	clientProtocols.SetUnencryptedHTTP2(true)
	transport := &http.Transport{Protocols: clientProtocols}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}

	pr, pw := io.Pipe()
	defer func() { _ = pw.Close() }()
	go func() { _, _ = pw.Write([]byte(`{"model":"claude-sonnet-4-5","messages":[`)) }()
	req, err := http.NewRequest(http.MethodPost, "http://"+addr+"/v1/messages", pr)
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.ContentLength = 1 << 20

	start := time.Now()
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, 2, resp.ProtoMajor)
	require.Equal(t, http.StatusRequestTimeout, resp.StatusCode)
	require.GreaterOrEqual(t, time.Since(start), 900*time.Millisecond)
	require.Less(t, time.Since(start), 5*time.Second)
}

// P1-01 regression: HTTP/1.1 requests carrying Upgrade: h2c headers with a
// request body must NEVER bypass WithBodyReadTimeout or MaxBytesHandler via
// legacy x/net/http2/h2c Upgrade buffering.
func TestHTTPServerH2CUpgradeRequestProtectedByReadTimeoutAndMaxBytes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	newServer := func(t *testing.T, maxBody int64) (string, func()) {
		t.Helper()
		r := gin.New()
		groupID := int64(1)
		r.POST("/v1/messages", func(c *gin.Context) {
			c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 1, UserID: 1, GroupID: &groupID})
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1, Concurrency: 1})
			c.Next()
		}, (&handler.GatewayHandler{}).Messages)
		cfg := ingressTestConfig()
		cfg.Server.MaxRequestBodySize = maxBody
		cfg.Gateway.MaxBodySize = maxBody
		cfg.Gateway.RequestBodyReadTimeoutSeconds = 1
		cfg.Server.H2C.Enabled = true
		cfg.Server.H2C.MaxConcurrentStreams = 50
		cfg.Server.H2C.IdleTimeout = 75
		cfg.Server.H2C.MaxReadFrameSize = 1 << 20
		cfg.Server.H2C.MaxUploadBufferPerConnection = 2 << 20
		cfg.Server.H2C.MaxUploadBufferPerStream = 512 << 10
		return serveBodyReadTimeoutTCPServer(t, ProvideHTTPServer(cfg, r))
	}

	t.Run("stalled_upgrade_body_returns_408", func(t *testing.T) {
		addr, stop := newServer(t, 0)
		defer stop()

		conn, err := net.DialTimeout("tcp", addr, time.Second)
		require.NoError(t, err)
		defer func() { _ = conn.Close() }()
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))

		rawReq := "POST /v1/messages HTTP/1.1\r\n" +
			"Host: test\r\n" +
			"Connection: Upgrade, HTTP2-Settings\r\n" +
			"Upgrade: h2c\r\n" +
			"HTTP2-Settings: AAMAAABkAARAAAAAAAIAAAAA\r\n" +
			"Content-Type: application/json\r\n" +
			"Content-Length: 1048576\r\n" +
			"\r\n" +
			`{"model":"claude-sonnet-4-5","messages":[`
		_, err = io.WriteString(conn, rawReq)
		require.NoError(t, err)

		start := time.Now()
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		require.NoError(t, err)
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()

		require.Equal(t, http.StatusRequestTimeout, resp.StatusCode, string(body))
		require.Contains(t, string(body), "Timed out reading request body")
		require.True(t, resp.Close)
		require.GreaterOrEqual(t, time.Since(start), 900*time.Millisecond)
		require.Less(t, time.Since(start), 5*time.Second)
	})

	t.Run("oversized_upgrade_body_returns_413", func(t *testing.T) {
		addr, stop := newServer(t, 64)
		defer stop()

		conn, err := net.DialTimeout("tcp", addr, time.Second)
		require.NoError(t, err)
		defer func() { _ = conn.Close() }()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

		oversized := `{"model":"claude-sonnet-4-5","padding":"` + string(bytes.Repeat([]byte("a"), 256)) + `"}`
		rawReq := "POST /v1/messages HTTP/1.1\r\n" +
			"Host: test\r\n" +
			"Connection: Upgrade, HTTP2-Settings\r\n" +
			"Upgrade: h2c\r\n" +
			"HTTP2-Settings: AAMAAABkAARAAAAAAAIAAAAA\r\n" +
			"Content-Type: application/json\r\n" +
			"Content-Length: " + strconv.Itoa(len(oversized)) + "\r\n" +
			"\r\n" +
			oversized
		_, err = io.WriteString(conn, rawReq)
		require.NoError(t, err)

		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		require.NoError(t, err)
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()

		require.Equal(t, http.StatusRequestEntityTooLarge, resp.StatusCode, string(body))
		require.Contains(t, string(body), pkghttputil.RequestBodyTooLargeClientMessage)
	})
}
