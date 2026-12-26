//go:build unit

package service

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const previewKey = "sk-preview-test-only"

func previewInput() ModelPreviewInput {
	return ModelPreviewInput{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, APIKey: previewKey, ModelMapping: map[string]string{"manual": "not-live"}}
}

func previewResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func previewLookup(context.Context, string) ([]net.IPAddr, error) {
	return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}}, nil
}

func requirePreviewError(t *testing.T, err error, kind UpstreamModelSyncErrorKind) {
	t.Helper()
	var failure *UpstreamModelSyncError
	require.ErrorAs(t, err, &failure)
	require.Equal(t, kind, failure.Kind)
	require.NotContains(t, err.Error(), previewKey)
	require.NotContains(t, err.Error(), "proxy-pass")
}

func TestModelPreviewLiveBuildersAndStringCatalog(t *testing.T) {
	// No account repository, scheduler, saved HTTP client or OAuth providers.
	s := &AccountTestService{cfg: upstreamModelSyncTestConfig()}
	for _, tc := range []struct{ platform, base, host, path, header, prefix, body string }{
		{PlatformOpenAI, "", "api.openai.com", "/v1/models", "Authorization", "Bearer ", `{"data":[{"id":"z"},{"id":"a"},{"id":"z"}]}`},
		{PlatformAnthropic, "", "api.anthropic.com", "/v1/models", "x-api-key", "", `[{"id":"a"},{"id":"z"}]`},
		{PlatformGemini, "", "generativelanguage.googleapis.com", "/v1beta/models", "x-goog-api-key", "", `{"models":[{"name":"models/z"},{"name":"models/a"}]}`},
		{PlatformAntigravity, "https://gateway.example/antigravity/", "gateway.example", "/antigravity/v1/models", "x-api-key", "", `{"data":[{"id":"z"},{"id":"a"}]}`},
		{PlatformGrok, "", "api.x.ai", "/v1/models", "Authorization", "Bearer ", `{"data":[{"model":"a","id":"display"},{"modelId":"z"}]}`},
		{PlatformOpenAI, "https://gateway.example/api/v1", "gateway.example", "/api/v1/models", "Authorization", "Bearer ", `{"data":[{"id":"a","display_name":"sk-preview-test-only"},{"id":"z"},{"id":"prefix-sk-preview-test-only"},{"id":"Bearer other-token"}]}`},
	} {
		t.Run(tc.platform+tc.path, func(t *testing.T) {
			in := previewInput()
			in.Platform, in.BaseURL = tc.platform, tc.base
			calls := 0
			network := modelPreviewNetwork{lookup: previewLookup, roundTrip: func(tr *http.Transport, r *http.Request) (*http.Response, error) {
				calls++
				deadline, ok := r.Context().Deadline()
				require.True(t, ok)
				require.WithinDuration(t, time.Now().Add(15*time.Second), deadline, time.Second)
				require.Nil(t, tr.Proxy)
				require.Equal(t, tc.host, tr.TLSClientConfig.ServerName)
				require.False(t, tr.TLSClientConfig.InsecureSkipVerify)
				require.Equal(t, tc.host, r.Host)
				require.Equal(t, "https://8.8.8.8:443"+tc.path, r.URL.String())
				require.Equal(t, "GET", r.Method)
				require.Equal(t, tc.prefix+previewKey, r.Header.Get(tc.header))
				return previewResponse(200, tc.body), nil
			}}
			got, err := s.previewUpstreamModels(context.Background(), in, nil, network)
			require.NoError(t, err)
			require.Equal(t, 1, calls)
			b, err := json.Marshal(got)
			require.NoError(t, err)
			require.JSONEq(t, `{"models":["a","z"]}`, string(b))
		})
	}
}

func TestModelPreviewConcurrentRequestsKeepCredentialsSeparate(t *testing.T) {
	s := &AccountTestService{cfg: upstreamModelSyncTestConfig()}
	for _, host := range []string{"one.example", "two.example"} {
		t.Run(host, func(t *testing.T) {
			t.Parallel()
			in := previewInput()
			in.BaseURL, in.APIKey = "https://"+host, previewKey+host
			n := modelPreviewNetwork{lookup: previewLookup, roundTrip: func(tr *http.Transport, r *http.Request) (*http.Response, error) {
				require.Equal(t, host, r.Host)
				require.Equal(t, host, tr.TLSClientConfig.ServerName)
				require.Equal(t, "Bearer "+in.APIKey, r.Header.Get("Authorization"))
				return previewResponse(200, `{"models":[{"id":"`+host+`"}]}`), nil
			}}
			got, err := s.previewUpstreamModels(context.Background(), in, nil, n)
			require.NoError(t, err)
			require.Equal(t, []string{host}, got.Models)
		})
	}
}

type previewProxyReader struct {
	calls int
	proxy *Proxy
}

func (p *previewProxyReader) GetProxy(context.Context, int64) (*Proxy, error) {
	p.calls++
	return p.proxy, nil
}

func TestModelPreviewRejectsBeforeProxyDNSOrHTTP(t *testing.T) {
	s := &AccountTestService{cfg: upstreamModelSyncTestConfig()}
	s.cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	s.cfg.Security.URLAllowlist.AllowPrivateHosts = true
	proxies := &previewProxyReader{}
	id := int64(42)
	check := func(in ModelPreviewInput, kind UpstreamModelSyncErrorKind) {
		t.Helper()
		in.ProxyID = &id
		// Nil lookup/roundTrip would panic if either were reached.
		_, err := s.previewUpstreamModels(context.Background(), in, proxies, modelPreviewNetwork{})
		requirePreviewError(t, err, kind)
		require.Zero(t, proxies.calls)
	}
	for _, platform := range []string{"", "kimi", "zhipu", "deepseek", "seedace", "ollama", "composite", "unknown", "OpenAI", previewKey} {
		in := previewInput()
		in.Platform = platform
		check(in, UpstreamModelSyncErrorUnsupported)
	}
	for _, typ := range []string{"", "oauth", "setup-token", "service_account", "upstream", "bedrock", "APIKEY", previewKey} {
		in := previewInput()
		in.Type = typ
		check(in, UpstreamModelSyncErrorUnsupported)
	}
	for _, key := range []string{"", "  ", "key\r\nX: bad"} {
		in := previewInput()
		in.APIKey = key
		check(in, UpstreamModelSyncErrorConfiguration)
	}
	for _, base := range []string{" ", "relative", "http://api.example", "https://user:proxy-pass@api.example", "https://api.example?", "https://api.example?k=v", "https://api.example#", "https://api.example#x", "https://127.0.0.1", "https://8.8.8.8", "https://[::1]", "https://[2606:4700:4700::1111]", "https://localhost", "https://metadata.google.internal", "https://metadata.goog", "https://bad.example:65536"} {
		in := previewInput()
		in.BaseURL = base
		check(in, UpstreamModelSyncErrorConfiguration)
	}
	for _, base := range []string{"", "https://gateway.example", "https://gateway.example/path?x=/antigravity", "https://cloudcode-pa.googleapis.com/antigravity", "https://daily-cloudcode-pa.googleapis.com"} {
		in := previewInput()
		in.Platform, in.BaseURL = PlatformAntigravity, base
		check(in, UpstreamModelSyncErrorConfiguration)
	}
	s.cfg.Security.URLAllowlist.Enabled = true
	s.cfg.Security.URLAllowlist.UpstreamHosts = []string{"only.example"}
	check(previewInput(), UpstreamModelSyncErrorConfiguration)
}

func TestModelPreviewRejectsMixedDNSAndPinsRedirects(t *testing.T) {
	s := &AccountTestService{cfg: upstreamModelSyncTestConfig()}
	for _, blocked := range []string{"127.0.0.1", "10.0.1.1", "169.254.169.254", "100.100.100.200", "0.0.0.0", "::1", "fe80::2", "fd00::2", "::ffff:192.168.1.1", "64:ff9b::a00:1", "224.0.0.1"} {
		n := modelPreviewNetwork{lookup: func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}, {IP: net.ParseIP(blocked)}}, nil
		}}
		_, err := s.previewUpstreamModels(context.Background(), previewInput(), nil, n)
		requirePreviewError(t, err, UpstreamModelSyncErrorConfiguration)
	}
	for _, location := range []string{"/next", "https://other.example/next", "//api.openai.com:8443/next", "http://api.openai.com", "https://user@api.openai.com", "/next?query", "/next#fragment", "/loop"} {
		lookups, calls := 0, 0
		n := modelPreviewNetwork{lookup: func(ctx context.Context, host string) ([]net.IPAddr, error) {
			lookups++
			require.Equal(t, "api.openai.com", host)
			return previewLookup(ctx, host)
		}, roundTrip: func(_ *http.Transport, req *http.Request) (*http.Response, error) {
			calls++
			require.Equal(t, "8.8.8.8:443", req.URL.Host)
			if req.URL.Path == "/next" {
				return previewResponse(200, `{"data":[]}`), nil
			}
			resp := previewResponse(302, "")
			resp.Header.Set("Location", location)
			return resp, nil
		}}
		got, err := s.previewUpstreamModels(context.Background(), previewInput(), nil, n)
		require.Equal(t, 1, lookups)
		if location == "/next" {
			require.NoError(t, err)
			require.Equal(t, []string{}, got.Models)
			require.Equal(t, 2, calls)
		} else {
			requirePreviewError(t, err, UpstreamModelSyncErrorConfiguration)
			if location == "/loop" {
				require.Equal(t, 4, calls)
			} else {
				require.Equal(t, 1, calls)
			}
		}
	}
}

func TestModelPreviewUpstreamFailuresAreSafeAndNeverUseMapping(t *testing.T) {
	s := &AccountTestService{cfg: upstreamModelSyncTestConfig()}
	for _, tc := range []struct {
		status int
		body   string
		err    error
	}{
		{0, "", errors.New("Bearer " + previewKey + " proxy-pass")}, {0, "", context.DeadlineExceeded},
		{401, previewKey, nil}, {404, previewKey, nil}, {500, "proxy-pass", nil},
		{200, previewKey, nil}, {200, `{"error":"sk-preview-test-only"}`, nil},
		{200, `{"error":{"message":"sk-preview-test-only"},"data":[]}`, nil},
		{200, `{"error":"sk-preview-test-only","data":[{"id":"not-live"}]}`, nil},
		{200, `{"data":[]}` + strings.Repeat(" ", 2<<20), nil},
	} {
		n := modelPreviewNetwork{lookup: previewLookup, roundTrip: func(*http.Transport, *http.Request) (*http.Response, error) {
			if tc.err != nil {
				return nil, tc.err
			}
			return previewResponse(tc.status, tc.body), nil
		}}
		got, err := s.previewUpstreamModels(context.Background(), previewInput(), nil, n)
		require.Nil(t, got)
		requirePreviewError(t, err, UpstreamModelSyncErrorUpstream)
		if len(tc.body) > 2<<20 {
			require.ErrorIs(t, err, ErrUpstreamResponseBodyTooLarge)
		}
	}
	n := modelPreviewNetwork{lookup: func(context.Context, string) ([]net.IPAddr, error) { return nil, errors.New(previewKey) }}
	_, err := s.previewUpstreamModels(context.Background(), previewInput(), nil, n)
	requirePreviewError(t, err, UpstreamModelSyncErrorUpstream)
}

func TestModelPreviewProxyNoFallbackOrReflectedCredentials(t *testing.T) {
	s := &AccountTestService{cfg: upstreamModelSyncTestConfig()}
	in := previewInput()
	id := int64(1)
	in.ProxyID = &id
	past := time.Now().Add(-time.Hour)
	for _, p := range []*Proxy{nil, {Status: "disabled"}, {Status: StatusActive, ExpiresAt: &past}, {Status: StatusActive, Protocol: "http", Host: "127.0.0.1", Port: 8080}, {Status: StatusActive, Protocol: "ftp", Host: "proxy.example", Port: 21}} {
		_, err := s.previewUpstreamModels(context.Background(), in, &previewProxyReader{proxy: p}, modelPreviewNetwork{})
		requirePreviewError(t, err, UpstreamModelSyncErrorConfiguration)
	}
	for _, scheme := range []string{"http", "https", "socks5", "socks5h"} {
		p := &Proxy{Status: StatusActive, Protocol: scheme, Host: "proxy.example", Port: 8080, Username: "proxy-user", Password: "proxy-pass"}
		reader := &previewProxyReader{proxy: p}
		n := modelPreviewNetwork{lookup: func(ctx context.Context, host string) ([]net.IPAddr, error) {
			if host == p.Host {
				return []net.IPAddr{{IP: net.ParseIP("1.1.1.1")}}, nil
			}
			return previewLookup(ctx, host)
		}, roundTrip: func(tr *http.Transport, req *http.Request) (*http.Response, error) {
			u, err := tr.Proxy(req)
			require.NoError(t, err)
			require.Equal(t, "1.1.1.1:8080", u.Host)
			require.Equal(t, "8.8.8.8:443", req.URL.Host)
			require.Empty(t, req.Header.Get("Proxy-Authorization"))
			return previewResponse(200, `{"models":[{"id":"proxy-user"},{"id":"prefix-proxy-pass"},{"id":"ok"}]}`), nil
		}}
		got, err := s.previewUpstreamModels(context.Background(), in, reader, n)
		require.NoError(t, err)
		require.Equal(t, []string{"ok"}, got.Models)
		require.Equal(t, 1, reader.calls)
	}
}

// Exercise net/http's actual CONNECT construction over an in-memory pipe.
func TestModelPreviewProxyConnectUsesPinnedAddress(t *testing.T) {
	s := &AccountTestService{cfg: upstreamModelSyncTestConfig()}
	in := previewInput()
	id := int64(7)
	in.ProxyID = &id
	p := &Proxy{Status: StatusActive, Protocol: "http", Host: "1.1.1.1", Port: 8080, Username: "proxy-user", Password: "proxy-pass"}
	client, server := net.Pipe()
	defer server.Close()
	defer client.Close()
	seen := make(chan *http.Request, 1)
	go func() {
		req, _ := http.ReadRequest(bufio.NewReader(server))
		seen <- req
		_ = server.Close()
	}()
	n := modelPreviewNetwork{lookup: previewLookup, roundTrip: func(tr *http.Transport, r *http.Request) (*http.Response, error) {
		tr.DialContext = func(_ context.Context, _, addr string) (net.Conn, error) {
			if addr != "1.1.1.1:8080" {
				return nil, errors.New("unexpected dial")
			}
			return client, nil
		}
		return tr.RoundTrip(r)
	}}
	_, err := s.previewUpstreamModels(context.Background(), in, &previewProxyReader{proxy: p}, n)
	requirePreviewError(t, err, UpstreamModelSyncErrorUpstream)
	_ = client.Close()
	req := <-seen
	require.NotNil(t, req)
	require.Equal(t, "CONNECT", req.Method)
	require.Equal(t, "8.8.8.8:443", req.Host)
	require.Empty(t, req.Header.Get("Authorization"))
	require.Equal(t, "Basic "+base64.StdEncoding.EncodeToString([]byte("proxy-user:proxy-pass")), req.Header.Get("Proxy-Authorization"))
}
