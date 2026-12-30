package service

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/servertiming"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestBuildVertexGeminiURL(t *testing.T) {
	got, err := buildVertexGeminiURL("my-project", "us-central1", "gemini-3-pro", "streamGenerateContent", true)
	require.NoError(t, err)
	require.Equal(t, "https://us-central1-aiplatform.googleapis.com/v1/projects/my-project/locations/us-central1/publishers/google/models/gemini-3-pro:streamGenerateContent?alt=sse", got)
}

func TestBuildVertexGeminiURLUsesGlobalEndpointHost(t *testing.T) {
	got, err := buildVertexGeminiURL("my-project", "global", "gemini-3-flash-preview", "streamGenerateContent", true)
	require.NoError(t, err)
	require.Equal(t, "https://aiplatform.googleapis.com/v1/projects/my-project/locations/global/publishers/google/models/gemini-3-flash-preview:streamGenerateContent?alt=sse", got)
}

func TestBuildVertexAnthropicURL(t *testing.T) {
	got, err := buildVertexAnthropicURL("my-project", "us-east5", "claude-sonnet-4-5@20250929", false)
	require.NoError(t, err)
	require.Equal(t, "https://us-east5-aiplatform.googleapis.com/v1/projects/my-project/locations/us-east5/publishers/anthropic/models/claude-sonnet-4-5@20250929:rawPredict", got)
}

func TestBuildVertexAnthropicURLUsesGlobalEndpointHost(t *testing.T) {
	got, err := buildVertexAnthropicURL("my-project", "global", "claude-haiku-4-5@20251001", true)
	require.NoError(t, err)
	require.Equal(t, "https://aiplatform.googleapis.com/v1/projects/my-project/locations/global/publishers/anthropic/models/claude-haiku-4-5@20251001:streamRawPredict", got)
}

func TestNormalizeVertexAnthropicModelID(t *testing.T) {
	require.Equal(t, "claude-sonnet-4-5@20250929", normalizeVertexAnthropicModelID("claude-sonnet-4-5-20250929"))
	require.Equal(t, "claude-sonnet-4-5@20250929", normalizeVertexAnthropicModelID("claude-sonnet-4-5@20250929"))
	require.Equal(t, "claude-sonnet-4-6", normalizeVertexAnthropicModelID("claude-sonnet-4-6"))
}

func TestBuildVertexAnthropicRequestBody(t *testing.T) {
	got, err := buildVertexAnthropicRequestBody([]byte(`{"model":"claude-sonnet-4-5","anthropic_version":"2023-06-01","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`))
	require.NoError(t, err)
	require.Equal(t, "", gjson.GetBytes(got, "model").String())
	require.Equal(t, vertexAnthropicVersion, gjson.GetBytes(got, "anthropic_version").String())
	require.Equal(t, int64(64), gjson.GetBytes(got, "max_tokens").Int())
	require.Equal(t, "hi", gjson.GetBytes(got, "messages.0.content").String())
}

func TestBuildVertexGeminiURLRejectsInvalidLocation(t *testing.T) {
	_, err := buildVertexGeminiURL("my-project", "us-central1/path", "gemini-3-pro", "generateContent", false)
	require.Error(t, err)
	require.Contains(t, err.Error(), "invalid vertex location")
}

func TestParseVertexServiceAccountKey(t *testing.T) {
	raw := `{
		"type": "service_account",
		"project_id": "vertex-proj",
		"private_key_id": "kid",
		"private_key": "-----BEGIN PRIVATE KEY-----\nabc\n-----END PRIVATE KEY-----\n",
		"client_email": "svc@vertex-proj.iam.gserviceaccount.com"
	}`
	account := &Account{
		Type:     AccountTypeServiceAccount,
		Platform: PlatformGemini,
		Credentials: map[string]any{
			"service_account_json": raw,
		},
	}
	key, err := parseVertexServiceAccountKey(account)
	require.NoError(t, err)
	require.Equal(t, "vertex-proj", key.ProjectID)
	require.Equal(t, "svc@vertex-proj.iam.gserviceaccount.com", key.ClientEmail)
	require.Equal(t, vertexDefaultTokenURL, key.TokenURI)
	require.True(t, strings.Contains(key.PrivateKey, "BEGIN PRIVATE KEY"))
}

func TestVertexServiceAccountProxyURL(t *testing.T) {
	proxyID := int64(7)
	account := &Account{
		ProxyID: &proxyID,
		Proxy: &Proxy{
			Protocol: "http",
			Host:     "proxy.example.com",
			Port:     8080,
		},
	}

	require.Equal(t, "http://proxy.example.com:8080", vertexServiceAccountProxyURL(account))
	require.Empty(t, vertexServiceAccountProxyURL(&Account{Proxy: account.Proxy}))
	require.Empty(t, vertexServiceAccountProxyURL(&Account{ProxyID: &proxyID}))
}

func TestVertexServiceAccountHTTPClientRecordsDependency(t *testing.T) {
	client, err := newVertexServiceAccountHTTPClient("")
	require.NoError(t, err)
	wrapped, ok := client.Transport.(interface{ Unwrap() http.RoundTripper })
	require.True(t, ok, "expected timing transport, got %T", client.Transport)
	transport, ok := wrapped.Unwrap().(*http.Transport)
	require.True(t, ok)
	origProxy := transport.Proxy
	origDialContext := transport.DialContext
	transport.Proxy = nil
	t.Cleanup(func() {
		transport.Proxy = origProxy
		transport.DialContext = origDialContext
		transport.CloseIdleConnections()
	})
	serverResult := make(chan error, 1)
	transport.DialContext = func(_ context.Context, network, address string) (net.Conn, error) {
		if network != "tcp" || address != "vertex-timing.invalid:80" {
			return nil, fmt.Errorf("unexpected dial: %s %s", network, address)
		}
		clientConn, serverConn := net.Pipe()
		t.Cleanup(func() { _ = clientConn.Close() })
		go func() {
			defer func() { _ = serverConn.Close() }()
			request, err := http.ReadRequest(bufio.NewReader(serverConn))
			if err == nil {
				err = request.Body.Close()
			}
			if err == nil {
				response := &http.Response{
					StatusCode: http.StatusNoContent, ProtoMajor: 1, ProtoMinor: 1,
					Close: true, Header: make(http.Header), Body: http.NoBody,
				}
				err = response.Write(serverConn)
			}
			serverResult <- err
		}()
		return clientConn, nil
	}
	collector := servertiming.New(time.Now())
	ctx := servertiming.WithCollector(contextWithTestTimeout(t), collector)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://vertex-timing.invalid/", nil)
	require.NoError(t, err)
	response, err := client.Do(request)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	require.Contains(t, collector.HeaderValue(time.Now(), "bypass"), "dep_http;dur=")
	select {
	case err := <-serverResult:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal("in-memory HTTP server did not finish")
	}
}

func TestExchangeVertexServiceAccountTokenUsesProxy(t *testing.T) {
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	pemBytes := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(privateKey),
	})

	const proxyHost = "vertex-proxy.invalid:8080"
	const tokenURI = "http://vertex-token.invalid/token"
	key := &vertexServiceAccountKey{
		ClientEmail: "fixture@vertex-token.invalid",
		PrivateKey:  string(pemBytes),
		TokenURI:    tokenURI,
	}
	type proxyResult struct {
		request *http.Request
		err     error
	}
	seen := make(chan proxyResult, 1)
	newClient := func(proxyURL string) (*http.Client, error) {
		client, err := newVertexServiceAccountHTTPClient(proxyURL)
		if err != nil {
			return nil, err
		}
		// V08-T44 给该 client 的 transport 套了 servertiming 包装层，这里先解包再注入
		// 假拨号器；timingRoundTripper 会把 RoundTrip 原样委托给底层 transport。
		base := client.Transport
		if unwrapper, ok := base.(interface{ Unwrap() http.RoundTripper }); ok {
			base = unwrapper.Unwrap()
		}
		transport, ok := base.(*http.Transport)
		require.True(t, ok, "expected *http.Transport, got %T", base)
		t.Cleanup(transport.CloseIdleConnections)
		transport.DialContext = func(_ context.Context, network, addr string) (net.Conn, error) {
			if network != "tcp" || addr != proxyHost {
				return nil, fmt.Errorf("unexpected proxy dial: %s %s", network, addr)
			}
			clientConn, proxyConn := net.Pipe()
			go func() {
				defer func() { _ = proxyConn.Close() }()
				var result proxyResult
				defer func() { seen <- result }()
				result.request, result.err = http.ReadRequest(bufio.NewReader(proxyConn))
				if result.err != nil {
					return
				}
				if result.err = result.request.ParseForm(); result.err != nil {
					return
				}
				const payload = `{"access_token":"proxied-token","token_type":"Bearer","expires_in":3600}`
				response := &http.Response{
					StatusCode: http.StatusOK, ProtoMajor: 1, ProtoMinor: 1, Close: true,
					Header:        http.Header{"Content-Type": {"application/json"}},
					ContentLength: int64(len(payload)), Body: io.NopCloser(strings.NewReader(payload)),
				}
				result.err = response.Write(proxyConn)
			}()
			return clientConn, nil
		}
		return client, nil
	}

	ctx := contextWithTestTimeout(t)
	token, ttl, err := exchangeVertexServiceAccountTokenWithClientFactory(ctx, key, "http://"+proxyHost, newClient)
	require.NoError(t, err)
	require.Equal(t, "proxied-token", token)
	require.Equal(t, 55*time.Minute, ttl)

	select {
	case got := <-seen:
		require.NoError(t, got.err)
		require.Equal(t, http.MethodPost, got.request.Method)
		require.Equal(t, tokenURI, got.request.RequestURI, "a proxy must receive an absolute-form request target")
		require.Equal(t, "urn:ietf:params:oauth:grant-type:jwt-bearer", got.request.PostForm.Get("grant_type"))
		require.NotEmpty(t, got.request.PostForm.Get("assertion"))
	case <-ctx.Done():
		t.Fatal("token request did not reach proxy")
	}
}

func contextWithTestTimeout(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestIsVertexAPIKey(t *testing.T) {
	apiKeyCreds := map[string]any{"auth_mode": "apikey", "api_key": "k"}
	require.True(t, (&Account{Platform: PlatformGemini, Type: AccountTypeServiceAccount, Credentials: apiKeyCreds}).IsVertexAPIKey())
	require.False(t, (&Account{Platform: PlatformGemini, Type: AccountTypeServiceAccount, Credentials: map[string]any{"service_account_json": "{}"}}).IsVertexAPIKey())
	require.False(t, (&Account{Platform: PlatformAnthropic, Type: AccountTypeServiceAccount, Credentials: apiKeyCreds}).IsVertexAPIKey())
	require.False(t, (&Account{Platform: PlatformGemini, Type: AccountTypeAPIKey, Credentials: apiKeyCreds}).IsVertexAPIKey())
}

func TestBuildVertexGeminiAccountURL(t *testing.T) {
	cases := []struct {
		name        string
		credentials map[string]any
		want        string
	}{
		{
			name:        "api key without project uses express global endpoint",
			credentials: map[string]any{"auth_mode": "apikey", "api_key": "k", "location": "us-central1"},
			want:        "https://aiplatform.googleapis.com/v1/publishers/google/models/gemini-3-flash-preview:streamGenerateContent?alt=sse",
		},
		{
			name:        "api key with project uses project endpoint",
			credentials: map[string]any{"auth_mode": "apikey", "api_key": "k", "project_id": "my-project", "location": "us-central1"},
			want:        "https://us-central1-aiplatform.googleapis.com/v1/projects/my-project/locations/us-central1/publishers/google/models/gemini-3-flash-preview:streamGenerateContent?alt=sse",
		},
		{
			name:        "service account uses project endpoint",
			credentials: map[string]any{"project_id": "sa-project", "location": "global"},
			want:        "https://aiplatform.googleapis.com/v1/projects/sa-project/locations/global/publishers/google/models/gemini-3-flash-preview:streamGenerateContent?alt=sse",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			account := &Account{Platform: PlatformGemini, Type: AccountTypeServiceAccount, Credentials: tc.credentials}
			got, err := buildVertexGeminiAccountURL(account, "gemini-3-flash-preview", "streamGenerateContent", true)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}

	account := &Account{Platform: PlatformGemini, Type: AccountTypeServiceAccount, Credentials: map[string]any{"auth_mode": "apikey", "api_key": "k"}}
	_, err := buildVertexGeminiAccountURL(account, "gemini-3-flash-preview", "rawPredict", false)
	require.ErrorContains(t, err, "unsupported vertex gemini action")
}

func TestSetVertexGeminiAuthUsesAPIKeyHeader(t *testing.T) {
	account := &Account{Platform: PlatformGemini, Type: AccountTypeServiceAccount, Credentials: map[string]any{"auth_mode": "apikey", "api_key": " vertex-key "}}
	req := httptest.NewRequest(http.MethodPost, "https://aiplatform.googleapis.com/v1/publishers/google/models/gemini-3-flash-preview:generateContent", nil)

	require.NoError(t, setVertexGeminiAuth(context.Background(), req, account, nil))
	require.Equal(t, "vertex-key", req.Header.Get("x-goog-api-key"))
	require.Empty(t, req.Header.Get("Authorization"))

	account.Credentials["api_key"] = ""
	require.ErrorContains(t, setVertexGeminiAuth(context.Background(), req, account, nil), "vertex api_key not configured")
}
