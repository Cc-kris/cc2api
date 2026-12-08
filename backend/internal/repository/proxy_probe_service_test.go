package repository

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/httpclient"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// proxyProbeFixtureSeq gives each test a distinct fake proxy URL so each one
// gets its own cached httpclient entry and its own transport.
var proxyProbeFixtureSeq atomic.Int64

type ProxyProbeServiceSuite struct {
	suite.Suite
	ctx       context.Context
	proxySrv  *httptest.Server
	proxyURL  string
	proxyAddr string
	transport *http.Transport
	prober    *proxyProbeService
}

func (s *ProxyProbeServiceSuite) SetupTest() {
	s.ctx = context.Background()
	s.prober = &proxyProbeService{
		allowPrivateHosts: true,
	}
}

func (s *ProxyProbeServiceSuite) TearDownTest() {
	if s.proxySrv != nil {
		s.proxySrv.Close()
		s.proxySrv = nil
	}
}

// setupProxyServer serves the fake proxy from Go's in-memory httptest network.
// ProbeProxy builds its client through httpclient.GetClient, so this prewarms
// the cached client for the exact options ProbeProxy will use, then replaces
// only that transport's DialContext. Each test uses a unique proxy host, so
// the shared cache entry is never reused across tests.
func (s *ProxyProbeServiceSuite) setupProxyServer(handler http.HandlerFunc) {
	s.proxySrv = httptest.NewTestServer(s.T(), handler)
	seq := proxyProbeFixtureSeq.Add(1)
	s.proxyAddr = fmt.Sprintf("probe-proxy-%d.test:8080", seq)
	s.proxyURL = "http://" + s.proxyAddr

	client, err := httpclient.GetClient(httpclient.Options{
		ProxyURL:           s.proxyURL,
		Timeout:            defaultProxyProbeTimeout,
		InsecureSkipVerify: s.prober.insecureSkipVerify,
		ValidateResolvedIP: s.prober.validateResolvedIP,
		AllowPrivateHosts:  s.prober.allowPrivateHosts,
	})
	require.NoError(s.T(), err)
	rt := client.Transport
	for {
		unwrapper, ok := rt.(interface{ Unwrap() http.RoundTripper })
		if !ok {
			break
		}
		rt = unwrapper.Unwrap()
	}
	transport, ok := rt.(*http.Transport)
	require.True(s.T(), ok, "expected *http.Transport")
	s.transport = transport

	fixtureDial := s.proxySrv.Client().Transport.(*http.Transport).DialContext
	s.routeProxyDial(func(ctx context.Context, network, address string) (net.Conn, error) {
		if network != "tcp" || address != s.proxyAddr {
			return nil, fmt.Errorf("unexpected proxy dial: %s %s", network, address)
		}
		return fixtureDial(ctx, network, address)
	})
}

// routeProxyDial replaces the socket dial of the prewarmed transport only.
func (s *ProxyProbeServiceSuite) routeProxyDial(dial func(context.Context, string, string) (net.Conn, error)) {
	require.NotNil(s.T(), s.transport, "setupProxyServer must run first")
	s.transport.DialContext = dial
	s.T().Cleanup(s.transport.CloseIdleConnections)
}

func (s *ProxyProbeServiceSuite) TestProbeProxy_InvalidProxyURL() {
	_, _, err := s.prober.ProbeProxy(s.ctx, "://bad")
	require.Error(s.T(), err)
	require.ErrorContains(s.T(), err, "failed to create proxy client")
}

func (s *ProxyProbeServiceSuite) TestProbeProxy_UnsupportedProxyScheme() {
	_, _, err := s.prober.ProbeProxy(s.ctx, "ftp://127.0.0.1:1")
	require.Error(s.T(), err)
	require.ErrorContains(s.T(), err, "failed to create proxy client")
}

func (s *ProxyProbeServiceSuite) TestProbeProxy_Success_IPAPI() {
	s.setupProxyServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 检查是否是 ip-api 请求
		if strings.Contains(r.RequestURI, "ip-api.com") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"status":"success","query":"1.2.3.4","city":"c","regionName":"r","country":"cc","countryCode":"CC"}`)
			return
		}
		// 其他请求返回错误
		w.WriteHeader(http.StatusServiceUnavailable)
	}))

	info, latencyMs, err := s.prober.ProbeProxy(s.ctx, s.proxyURL)
	require.NoError(s.T(), err, "ProbeProxy")
	require.GreaterOrEqual(s.T(), latencyMs, int64(0), "unexpected latency")
	require.Equal(s.T(), "1.2.3.4", info.IP)
	require.Equal(s.T(), "c", info.City)
	require.Equal(s.T(), "r", info.Region)
	require.Equal(s.T(), "cc", info.Country)
	require.Equal(s.T(), "CC", info.CountryCode)
}

func (s *ProxyProbeServiceSuite) TestProbeProxy_Success_HTTPBinFallback() {
	s.setupProxyServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// ip-api 失败
		if strings.Contains(r.RequestURI, "ip-api.com") {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		// httpbin 成功
		if strings.Contains(r.RequestURI, "httpbin.org") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"origin": "5.6.7.8"}`)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))

	info, latencyMs, err := s.prober.ProbeProxy(s.ctx, s.proxyURL)
	require.NoError(s.T(), err, "ProbeProxy should fallback to httpbin")
	require.GreaterOrEqual(s.T(), latencyMs, int64(0), "unexpected latency")
	require.Equal(s.T(), "5.6.7.8", info.IP)
}

func (s *ProxyProbeServiceSuite) TestProbeProxy_AllFailed() {
	s.setupProxyServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))

	_, _, err := s.prober.ProbeProxy(s.ctx, s.proxyURL)
	require.Error(s.T(), err)
	require.ErrorContains(s.T(), err, "all probe URLs failed")
}

func (s *ProxyProbeServiceSuite) TestProbeProxy_InvalidJSON() {
	s.setupProxyServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.RequestURI, "ip-api.com") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, "not-json")
			return
		}
		// httpbin 也返回无效响应
		if strings.Contains(r.RequestURI, "httpbin.org") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, "not-json")
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))

	_, _, err := s.prober.ProbeProxy(s.ctx, s.proxyURL)
	require.Error(s.T(), err)
	require.ErrorContains(s.T(), err, "all probe URLs failed")
}

func (s *ProxyProbeServiceSuite) TestProbeProxy_ProxyServerClosed() {
	s.setupProxyServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	s.proxySrv.Close()
	// A closed proxy refuses connections; simulate that at the dial boundary.
	s.routeProxyDial(func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("connection refused: proxy server closed")
	})

	_, _, err := s.prober.ProbeProxy(s.ctx, s.proxyURL)
	require.Error(s.T(), err, "expected error when proxy server is closed")
}

func (s *ProxyProbeServiceSuite) TestParseIPAPI_Success() {
	body := []byte(`{"status":"success","query":"1.2.3.4","city":"Beijing","regionName":"Beijing","country":"China","countryCode":"CN"}`)
	info, latencyMs, err := s.prober.parseIPAPI(body, 100)
	require.NoError(s.T(), err)
	require.Equal(s.T(), int64(100), latencyMs)
	require.Equal(s.T(), "1.2.3.4", info.IP)
	require.Equal(s.T(), "Beijing", info.City)
	require.Equal(s.T(), "Beijing", info.Region)
	require.Equal(s.T(), "China", info.Country)
	require.Equal(s.T(), "CN", info.CountryCode)
}

func (s *ProxyProbeServiceSuite) TestParseIPAPI_Failure() {
	body := []byte(`{"status":"fail","message":"rate limited"}`)
	_, _, err := s.prober.parseIPAPI(body, 100)
	require.Error(s.T(), err)
	require.ErrorContains(s.T(), err, "rate limited")
}

func (s *ProxyProbeServiceSuite) TestParseHTTPBin_Success() {
	body := []byte(`{"origin": "9.8.7.6"}`)
	info, latencyMs, err := s.prober.parseHTTPBin(body, 50)
	require.NoError(s.T(), err)
	require.Equal(s.T(), int64(50), latencyMs)
	require.Equal(s.T(), "9.8.7.6", info.IP)
}

func (s *ProxyProbeServiceSuite) TestParseHTTPBin_NoIP() {
	body := []byte(`{"origin": ""}`)
	_, _, err := s.prober.parseHTTPBin(body, 50)
	require.Error(s.T(), err)
	require.ErrorContains(s.T(), err, "no IP found")
}

func TestProxyProbeServiceSuite(t *testing.T) {
	suite.Run(t, new(ProxyProbeServiceSuite))
}
