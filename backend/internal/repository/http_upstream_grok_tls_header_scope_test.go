package repository

import (
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestGrokAC64FingerprintTransportScopesCLIHeaders(t *testing.T) {
	t.Setenv(xai.CLIVersionEnv, "1.0.20")
	require.Equal(t, "1.0.20", xai.ResolveCLIVersion(), "the service-layer semver floor is distinct from the final transport floor")

	for _, tc := range []struct {
		name, host, path string
		cli              bool
	}{
		{"cli", "cli-chat-proxy.grok.com", "/v1/responses", true},
		{"official", "api.x.ai", "/v1/chat/completions", false},
		{"unrelated", "cli-chat-proxy.grok.com.example.invalid", "/v1/videos/request-1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const accountID = 27064
			svc := NewHTTPUpstream(nil).(*httpUpstreamService)
			fingerprint := &tlsfingerprint.Profile{Name: "in-process-only"}
			entry, err := svc.getClientEntryWithTLS("", accountID, 1, fingerprint, service.HTTPUpstreamProfileDefault, false, false)
			require.NoError(t, err)
			var headers http.Header
			// Exercise DoWithTLS's actual cache/profile path without a TLS handshake or a socket.
			entry.client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				require.Nil(t, headers, "only one request should reach the transport")
				require.Equal(t, tc.host, req.URL.Hostname())
				require.Equal(t, tc.path, req.URL.Path)
				headers = req.Header.Clone()
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: http.NoBody, Request: req}, nil
			})}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://"+tc.host+tc.path, nil)
			require.NoError(t, err)
			req.Header.Set("User-Agent", "fixture-client/1.0")
			resp, err := svc.DoWithTLS(req, "", accountID, 1, fingerprint)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			require.NotNil(t, headers)
			if tc.cli {
				require.Equal(t, "xai-grok-cli", headers.Get("X-XAI-Token-Auth"))
				require.Equal(t, "1.0.46", headers.Get("X-Grok-Client-Version"))
				require.Equal(t, xai.CLIUserAgent("1.0.46"), headers.Get("User-Agent"))
			} else {
				require.Empty(t, headers.Get("X-XAI-Token-Auth"))
				require.Empty(t, headers.Get("X-Grok-Client-Version"))
				require.Equal(t, "fixture-client/1.0", headers.Get("User-Agent"))
			}
		})
	}
}
