package repository

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httpclient"
	"github.com/stretchr/testify/require"
)

var proxyProbeFixtureSeq atomic.Int64

type probeRoundTripFunc func(*http.Request) (*http.Response, error)

func (f probeRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

// Each fixture has its own cached client. No socket or DNS resolver is used.
func fakeProxyProbeClient(t *testing.T, prober *proxyProbeService, roundTrip probeRoundTripFunc) string {
	t.Helper()
	proxyURL := fmt.Sprintf("http://probe-proxy-%d.test:8080", proxyProbeFixtureSeq.Add(1))
	client, err := httpclient.GetClient(httpclient.Options{
		ProxyURL: proxyURL, Timeout: defaultProxyProbeTimeout,
		InsecureSkipVerify: prober.insecureSkipVerify,
		ValidateResolvedIP: prober.validateResolvedIP, AllowPrivateHosts: prober.allowPrivateHosts,
	})
	require.NoError(t, err)
	require.Equal(t, 10*time.Second, client.Timeout)
	original := client.Transport
	client.Transport = roundTrip
	t.Cleanup(func() { client.Transport = original })
	return proxyURL
}

func probeResponse(req *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}
}

func TestProxyProbeDefaultDestinations(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  *config.Config
	}{
		{"nil config", nil},
		{"empty config", &config.Config{}},
		{"explicit empty list", &config.Config{Security: config.SecurityConfig{ProxyProbe: config.ProxyProbeConfig{URLs: []config.ProxyProbeURL{}}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prober, ok := NewProxyExitInfoProber(tc.cfg).(*proxyProbeService)
			require.True(t, ok)
			var requests []string
			proxyURL := fakeProxyProbeClient(t, prober, func(req *http.Request) (*http.Response, error) {
				requests = append(requests, req.URL.String())
				require.Equal(t, http.MethodGet, req.Method)
				if len(requests) == 1 {
					return probeResponse(req, http.StatusServiceUnavailable, ""), nil
				}
				return probeResponse(req, http.StatusOK, `{"ip":"2001:db8::7"}`), nil
			})
			info, latency, err := prober.ProbeProxy(context.Background(), proxyURL)
			require.NoError(t, err)
			require.Equal(t, "2001:db8::7", info.IP)
			require.GreaterOrEqual(t, latency, int64(0))
			require.Equal(t, []string{"http://ip-api.com/json/?lang=zh-CN", "http://api64.ipify.org?format=json"}, requests)
			require.Equal(t, int64(1<<20), prober.maxResponseBytes)
		})
	}
}

func TestProxyProbeIPAPISuccessStopsFallback(t *testing.T) {
	prober, ok := NewProxyExitInfoProber(nil).(*proxyProbeService)
	require.True(t, ok)
	requests := 0
	proxyURL := fakeProxyProbeClient(t, prober, func(req *http.Request) (*http.Response, error) {
		requests++
		require.Equal(t, "http://ip-api.com/json/?lang=zh-CN", req.URL.String())
		return probeResponse(req, http.StatusOK, `{"status":"success","query":"192.0.2.1","city":"Test City","regionName":"Test Region","country":"Test Country","countryCode":"ZZ"}`), nil
	})
	info, _, err := prober.ProbeProxy(context.Background(), proxyURL)
	require.NoError(t, err)
	require.Equal(t, 1, requests)
	require.Equal(t, "192.0.2.1", info.IP)
	require.Equal(t, "Test City", info.City)
	require.Equal(t, "Test Region", info.Region)
	require.Equal(t, "Test Country", info.Country)
	require.Equal(t, "ZZ", info.CountryCode)
}

func TestProxyProbeCustomTraceOnly(t *testing.T) {
	cfg := &config.Config{}
	cfg.Security.ProxyProbe.URLs = []config.ProxyProbeURL{{URL: "https://trace.example.test/cdn-cgi/trace", Parser: "chatgpt-trace"}}
	prober, ok := NewProxyExitInfoProber(cfg).(*proxyProbeService)
	require.True(t, ok)
	// Construction takes a snapshot; subsequent configuration mutations do not change it.
	cfg.Security.ProxyProbe.URLs[0].URL = "https://unused.example.test/"
	for _, success := range []bool{true, false} {
		t.Run(fmt.Sprintf("success=%t", success), func(t *testing.T) {
			var requests []string
			proxyURL := fakeProxyProbeClient(t, prober, func(req *http.Request) (*http.Response, error) {
				requests = append(requests, req.URL.String())
				if !success {
					return nil, errors.New("synthetic connection failure")
				}
				return probeResponse(req, http.StatusOK, "fl=fixture\r\nip=2001:db8::9\r\nloc=ZZ\r\ntls=TLSv1.3\r\n"), nil
			})
			info, _, err := prober.ProbeProxy(context.Background(), proxyURL)
			if success {
				require.NoError(t, err)
				require.Equal(t, "2001:db8::9", info.IP)
				require.Equal(t, "ZZ", info.CountryCode)
			} else {
				require.ErrorContains(t, err, "all probe URLs failed")
			}
			require.Equal(t, []string{"https://trace.example.test/cdn-cgi/trace"}, requests)
		})
	}
}

func TestProxyProbeParsers(t *testing.T) {
	for _, tc := range []struct {
		name, parser, body, ip, region, countryCode string
	}{
		{"ip-api region fallback", "ip-api", `{"status":"success","query":"192.0.2.1","region":"fixture"}`, "192.0.2.1", "fixture", ""},
		{"ip-api failure", "ip-api", `{"status":"fail","message":"rate limited"}`, "", "", ""},
		{"ip-api invalid JSON", "ip-api", `not-json`, "", "", ""},
		{"ipify IPv4", "ipify", `{"ip":"192.0.2.2"}`, "192.0.2.2", "", ""},
		{"ipify IPv6", "ipify", `{"ip":"2001:db8::2"}`, "2001:db8::2", "", ""},
		{"ipify invalid JSON", "ipify", `not-json`, "", "", ""},
		{"ipify missing IP", "ipify", `{}`, "", "", ""},
		{"ipify invalid IP", "ipify", `{"ip":"invalid"}`, "", "", ""},
		{"trace IPv4", "chatgpt-trace", "ip=192.0.2.3\nloc=ZZ\n", "192.0.2.3", "", "ZZ"},
		{"trace IPv6", "chatgpt-trace", "ip=2001:db8::3\nloc=ZZ\n", "2001:db8::3", "", "ZZ"},
		{"trace missing IP", "chatgpt-trace", "loc=ZZ\n", "", "", ""},
		{"trace invalid IP", "chatgpt-trace", "ip=invalid\n", "", "", ""},
		{"unknown parser", "unknown", `{}`, "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prober := &proxyProbeService{}
			client := &http.Client{Transport: probeRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				return probeResponse(req, http.StatusOK, tc.body), nil
			})}
			info, _, err := prober.probeWithURL(context.Background(), client, "https://probe.example.test/", tc.parser)
			if tc.ip == "" {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.ip, info.IP)
			require.Equal(t, tc.region, info.Region)
			require.Equal(t, tc.countryCode, info.CountryCode)
		})
	}
}

type probeReadCloser struct {
	io.Reader
	read   int
	closed bool
}

func (r *probeReadCloser) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.read += n
	return n, err
}

func (r *probeReadCloser) Close() error { r.closed = true; return nil }

func TestProxyProbeBoundedResponse(t *testing.T) {
	for _, limit := range []int64{0, 64} {
		for _, oversized := range []bool{false, true} {
			t.Run(fmt.Sprintf("limit=%d/oversized=%t", limit, oversized), func(t *testing.T) {
				prober := &proxyProbeService{maxResponseBytes: limit}
				effective := limit
				if effective == 0 {
					effective = 1 << 20
				}
				body := `{"ip":"192.0.2.1"}`
				body += strings.Repeat(" ", int(effective)-len(body))
				if oversized {
					body += strings.Repeat(" ", 100)
				}
				reader := &probeReadCloser{Reader: strings.NewReader(body)}
				client := &http.Client{Transport: probeRoundTripFunc(func(req *http.Request) (*http.Response, error) {
					resp := probeResponse(req, http.StatusOK, "")
					resp.Body = reader
					return resp, nil
				})}
				_, _, err := prober.probeWithURL(context.Background(), client, "http://probe.example.test/", "ipify")
				if oversized {
					require.ErrorContains(t, err, "response exceeds limit")
					require.Equal(t, int(effective)+1, reader.read)
				} else {
					require.NoError(t, err)
					require.Equal(t, int(effective), reader.read)
				}
				require.True(t, reader.closed)
			})
		}
	}
}

func TestProxyProbeAllFailed(t *testing.T) {
	for _, invalidJSON := range []bool{false, true} {
		t.Run(fmt.Sprintf("invalidJSON=%t", invalidJSON), func(t *testing.T) {
			prober, ok := NewProxyExitInfoProber(nil).(*proxyProbeService)
			require.True(t, ok)
			requests := 0
			proxyURL := fakeProxyProbeClient(t, prober, func(req *http.Request) (*http.Response, error) {
				requests++
				if invalidJSON {
					return probeResponse(req, http.StatusOK, "not-json"), nil
				}
				return probeResponse(req, http.StatusServiceUnavailable, ""), nil
			})
			_, _, err := prober.ProbeProxy(context.Background(), proxyURL)
			require.ErrorContains(t, err, "all probe URLs failed")
			require.Equal(t, 2, requests)
		})
	}
}

func TestProxyProbeSecurityOptions(t *testing.T) {
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = true
	cfg.Security.URLAllowlist.AllowPrivateHosts = false
	cfg.Gateway.ProxyProbeResponseReadMaxBytes = 512
	prober, ok := NewProxyExitInfoProber(cfg).(*proxyProbeService)
	require.True(t, ok)
	require.True(t, prober.validateResolvedIP)
	require.False(t, prober.allowPrivateHosts)
	require.Equal(t, int64(512), prober.maxResponseBytes)
	for _, proxyURL := range []string{"://bad", "ftp://proxy.example.test:8080"} {
		_, _, err := prober.ProbeProxy(context.Background(), proxyURL)
		require.ErrorContains(t, err, "failed to create proxy client")
	}
	cfg.Security.ProxyProbe.InsecureSkipVerify = true
	rebuilt, ok := NewProxyExitInfoProber(cfg).(*proxyProbeService)
	require.True(t, ok)
	prober = rebuilt
	_, _, err := prober.ProbeProxy(context.Background(), "http://proxy.example.test:8080")
	require.ErrorContains(t, err, "insecure_skip_verify is not allowed")
}

func TestProxyProbeCanceledContext(t *testing.T) {
	prober, ok := NewProxyExitInfoProber(nil).(*proxyProbeService)
	require.True(t, ok)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	proxyURL := fakeProxyProbeClient(t, prober, func(req *http.Request) (*http.Response, error) {
		return nil, req.Context().Err()
	})
	_, _, err := prober.ProbeProxy(ctx, proxyURL)
	require.ErrorIs(t, err, context.Canceled)
}
