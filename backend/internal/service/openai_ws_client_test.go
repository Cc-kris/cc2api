package service

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCoderOpenAIWSClientDialer_CapturesHandshakeErrorBody(t *testing.T) {
	const host = "ws-handshake-fixture.invalid"
	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "websocket" || r.Header.Get("Sec-WebSocket-Key") == "" {
			http.Error(w, "expected WebSocket handshake", http.StatusBadRequest)
			return
		}
		w.Header().Set("X-Request-ID", "req-team-402")
		w.WriteHeader(http.StatusPaymentRequired)
		_, _ = w.Write([]byte(`{"detail":{"code":"deactivated_workspace"}}`))
	}))
	transport := server.Client().Transport
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.String() != "http://"+host+"/" || req.Host != host {
			return nil, errors.New("unexpected WS handshake fixture target")
		}
		return transport.RoundTrip(req)
	})}
	dialer := newOpenAIWSClientDialerWithHTTPClient(client)
	conn, status, headers, err := dialer.Dial(t.Context(), "ws://"+host+"/", nil, "")
	require.Nil(t, conn)
	require.Error(t, err)
	require.Equal(t, http.StatusPaymentRequired, status)
	require.Equal(t, "req-team-402", headers.Get("X-Request-ID"))
	var dialErr *openAIWSDialError
	require.ErrorAs(t, err, &dialErr)
	require.Equal(t, []byte(`{"detail":{"code":"deactivated_workspace"}}`), dialErr.ResponseBody)
}

func TestOpenAIWSConnPool_OptionalDirectHTTPClient(t *testing.T) {
	defaultPool := newOpenAIWSConnPool(nil)
	t.Cleanup(defaultPool.Close)
	require.Nil(t, defaultPool.clientDialer.(*coderOpenAIWSClientDialer).httpClient)

	const target = "http://ws-pool-client.invalid/v1/responses"
	const proxyURL = "http://ws-proxy.invalid:8080"
	var requests int
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests++
		require.Equal(t, http.MethodGet, req.Method)
		require.Equal(t, target, req.URL.String())
		require.Equal(t, "websocket", req.Header.Get("Upgrade"))
		return &http.Response{
			StatusCode: http.StatusServiceUnavailable,
			Header:     http.Header{"X-Request-Id": {"req-pool-direct"}},
			Body:       http.NoBody,
		}, nil
	})}
	pool := newOpenAIWSConnPoolWithHTTPClient(nil, client)
	t.Cleanup(pool.Close)
	dialer := pool.clientDialer.(*coderOpenAIWSClientDialer)
	_, status, headers, err := dialer.Dial(t.Context(), "ws"+strings.TrimPrefix(target, "http"), nil, "")
	require.Error(t, err)
	require.Equal(t, http.StatusServiceUnavailable, status)
	require.Equal(t, "req-pool-direct", headers.Get("X-Request-ID"))

	_, _, _, err = dialer.Dial(t.Context(), "ws"+strings.TrimPrefix(target, "http"), nil, "://bad")
	require.ErrorContains(t, err, "invalid proxy url")
	require.Equal(t, 1, requests, "a configured proxy must not use the direct client")

	proxyClient, err := dialer.proxyHTTPClient(proxyURL)
	require.NoError(t, err)
	require.NotSame(t, client, proxyClient)
	transport := proxyClient.Transport.(*http.Transport)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	require.NoError(t, err)
	proxy, err := transport.Proxy(req)
	require.NoError(t, err)
	require.Equal(t, proxyURL, proxy.String())
	passthrough := newOpenAIWSClientDialerWithHTTPClient(client).(*coderOpenAIWSClientDialer)
	passthroughProxyClient, err := passthrough.proxyHTTPClient(proxyURL)
	require.NoError(t, err)
	require.NotSame(t, proxyClient, passthroughProxyClient, "pool and passthrough keep separate proxy caches")
}

func TestCoderOpenAIWSClientDialer_ProxyHTTPClientReuse(t *testing.T) {
	dialer := newDefaultOpenAIWSClientDialer()
	impl, ok := dialer.(*coderOpenAIWSClientDialer)
	require.True(t, ok)

	c1, err := impl.proxyHTTPClient("http://127.0.0.1:8080")
	require.NoError(t, err)
	c2, err := impl.proxyHTTPClient("http://127.0.0.1:8080")
	require.NoError(t, err)
	require.Same(t, c1, c2, "同一代理地址应复用同一个 HTTP 客户端")

	c3, err := impl.proxyHTTPClient("http://127.0.0.1:8081")
	require.NoError(t, err)
	require.NotSame(t, c1, c3, "不同代理地址应分离客户端")
}

func TestCoderOpenAIWSClientDialer_ProxyHTTPClientInvalidURL(t *testing.T) {
	dialer := newDefaultOpenAIWSClientDialer()
	impl, ok := dialer.(*coderOpenAIWSClientDialer)
	require.True(t, ok)

	_, err := impl.proxyHTTPClient("://bad")
	require.Error(t, err)
}

func TestCoderOpenAIWSClientDialer_TransportMetricsSnapshot(t *testing.T) {
	dialer := newDefaultOpenAIWSClientDialer()
	impl, ok := dialer.(*coderOpenAIWSClientDialer)
	require.True(t, ok)

	_, err := impl.proxyHTTPClient("http://127.0.0.1:18080")
	require.NoError(t, err)
	_, err = impl.proxyHTTPClient("http://127.0.0.1:18080")
	require.NoError(t, err)
	_, err = impl.proxyHTTPClient("http://127.0.0.1:18081")
	require.NoError(t, err)

	snapshot := impl.SnapshotTransportMetrics()
	require.Equal(t, int64(1), snapshot.ProxyClientCacheHits)
	require.Equal(t, int64(2), snapshot.ProxyClientCacheMisses)
	require.InDelta(t, 1.0/3.0, snapshot.TransportReuseRatio, 0.0001)
}

func TestCoderOpenAIWSClientDialer_ProxyClientCacheCapacity(t *testing.T) {
	dialer := newDefaultOpenAIWSClientDialer()
	impl, ok := dialer.(*coderOpenAIWSClientDialer)
	require.True(t, ok)

	total := openAIWSProxyClientCacheMaxEntries + 32
	for i := 0; i < total; i++ {
		_, err := impl.proxyHTTPClient(fmt.Sprintf("http://127.0.0.1:%d", 20000+i))
		require.NoError(t, err)
	}

	impl.proxyMu.Lock()
	cacheSize := len(impl.proxyClients)
	impl.proxyMu.Unlock()

	require.LessOrEqual(t, cacheSize, openAIWSProxyClientCacheMaxEntries, "代理客户端缓存应受容量上限约束")
}

func TestCoderOpenAIWSClientDialer_ProxyClientCacheIdleTTL(t *testing.T) {
	dialer := newDefaultOpenAIWSClientDialer()
	impl, ok := dialer.(*coderOpenAIWSClientDialer)
	require.True(t, ok)

	oldProxy := "http://127.0.0.1:28080"
	_, err := impl.proxyHTTPClient(oldProxy)
	require.NoError(t, err)

	impl.proxyMu.Lock()
	oldEntry := impl.proxyClients[oldProxy]
	require.NotNil(t, oldEntry)
	oldEntry.lastUsedUnixNano = time.Now().Add(-openAIWSProxyClientCacheIdleTTL - time.Minute).UnixNano()
	impl.proxyMu.Unlock()

	// 触发一次新的代理获取，驱动 TTL 清理。
	_, err = impl.proxyHTTPClient("http://127.0.0.1:28081")
	require.NoError(t, err)

	impl.proxyMu.Lock()
	_, exists := impl.proxyClients[oldProxy]
	impl.proxyMu.Unlock()

	require.False(t, exists, "超过空闲 TTL 的代理客户端应被回收")
}

func TestCoderOpenAIWSClientDialer_ProxyTransportTLSHandshakeTimeout(t *testing.T) {
	dialer := newDefaultOpenAIWSClientDialer()
	impl, ok := dialer.(*coderOpenAIWSClientDialer)
	require.True(t, ok)

	client, err := impl.proxyHTTPClient("http://127.0.0.1:38080")
	require.NoError(t, err)
	require.NotNil(t, client)

	transport, ok := client.Transport.(*http.Transport)
	require.True(t, ok)
	require.NotNil(t, transport)
	require.Equal(t, 10*time.Second, transport.TLSHandshakeTimeout)
}
