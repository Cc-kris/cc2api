package repository

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// grokMediaTransportFixture prevents a wrong route/profile from falling back
// to a real transport, then delegates the unchanged request to repository Do.
type grokMediaTransportFixture struct {
	t       *testing.T
	service *httpUpstreamService
	entry   *upstreamClientEntry
	id      int64
	url     string
}

func (f grokMediaTransportFixture) Do(req *http.Request, proxy string, id int64, concurrency int) (*http.Response, error) {
	f.t.Helper()
	require.Equal(f.t, f.url, req.URL.String())
	require.Empty(f.t, proxy)
	require.Equal(f.t, f.id, id)
	require.Equal(f.t, 1, concurrency)
	profile := service.HTTPUpstreamProfileFromContext(req.Context())
	require.Equal(f.t, service.HTTPUpstreamProfileDefault, profile, "media must not select the text header-timeout profile")
	entry, err := f.service.getClientEntry(proxy, id, concurrency, profile, false, false)
	require.NoError(f.t, err)
	require.Same(f.t, f.entry, entry)
	return f.service.Do(req, proxy, id, concurrency)
}

func (f grokMediaTransportFixture) DoWithTLS(*http.Request, string, int64, int, *tlsfingerprint.Profile) (*http.Response, error) {
	f.t.Helper()
	f.t.Fatal("the media generation caller must use ordinary Do")
	return nil, nil
}

func TestGrokAC64MediaCallerUsesUnprofiledTransportAndScopedCLIIdentity(t *testing.T) {
	const version = "1.2.0"
	const fixtureUA = "fixture-media/1.0"
	t.Setenv(xai.CLIVersionEnv, version)
	const image = `{"model":"grok-imagine-image-quality","prompt":"draw clouds"}`
	const imageResponse = `{"data":[{"url":"https://images.fixture.invalid/clouds.png"}]}`
	const video = `{"model":"grok-imagine-video","prompt":"waves","resolution":"720p","duration":8}`
	const videoResponse = `{"request_id":"fixture-video-1"}`
	for _, tc := range []struct {
		name, accountType, baseURL, wantURL, credential, path, body, response string
		endpoint                                                              service.GrokMediaEndpoint
		cli                                                                   bool
	}{
		{
			name: "api_key_image_exact_cli", accountType: service.AccountTypeAPIKey,
			baseURL: xai.DefaultCLIBaseURL, wantURL: xai.DefaultCLIBaseURL + "/images/generations", credential: "fixture-cli-key",
			path: "/v1/images/generations", body: image, response: imageResponse, endpoint: service.GrokMediaEndpointImagesGenerations, cli: true,
		},
		{
			name: "oauth_video_uses_official_api", accountType: service.AccountTypeOAuth,
			baseURL: xai.DefaultCLIBaseURL, wantURL: xai.DefaultBaseURL + "/videos/generations", credential: "fixture-oauth-access",
			path: "/v1/videos/generations", body: video, response: videoResponse, endpoint: service.GrokMediaEndpointVideosGenerations,
		},
		{
			name: "api_key_image_custom_host", accountType: service.AccountTypeAPIKey,
			baseURL: "https://media.fixture.invalid/v1", wantURL: "https://media.fixture.invalid/v1/images/generations", credential: "fixture-custom-key",
			path: "/v1/images/generations", body: image, response: imageResponse, endpoint: service.GrokMediaEndpointImagesGenerations,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.Gateway.ResponseHeaderTimeout = 71
			cfg.Gateway.GrokResponseHeaderTimeout = 17
			credentials := map[string]any{
				"base_url": tc.baseURL, "header_override_enabled": true,
				"header_overrides": map[string]any{"user-agent": fixtureUA},
			}
			if tc.accountType == service.AccountTypeOAuth {
				credentials["access_token"] = tc.credential
				credentials["refresh_token"] = "fixture-unused-refresh"
				credentials["expires_at"] = time.Now().Add(24 * time.Hour).Format(time.RFC3339)
			} else {
				credentials["api_key"] = tc.credential
			}
			account := &service.Account{
				ID: 6401, Platform: service.PlatformGrok, Type: tc.accountType, Status: service.StatusActive,
				Schedulable: true, Concurrency: 1, Credentials: credentials,
			}
			upstream := NewHTTPUpstream(cfg).(*httpUpstreamService)
			entry, err := upstream.getClientEntry("", account.ID, account.Concurrency, service.HTTPUpstreamProfileDefault, false, false)
			require.NoError(t, err)
			require.Equal(t, 71*time.Second, entry.client.Transport.(*http.Transport).ResponseHeaderTimeout)
			calls := 0
			entry.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				require.Equal(t, http.MethodPost, req.Method)
				require.Equal(t, tc.wantURL, req.URL.String())
				require.Equal(t, "Bearer "+tc.credential, req.Header.Get("Authorization"))
				require.Equal(t, "application/json", req.Header.Get("Content-Type"))
				require.True(t, service.HTTPUpstreamRedirectsDisabled(req.Context()))
				body, err := io.ReadAll(req.Body)
				require.NoError(t, err)
				require.NoError(t, req.Body.Close())
				require.JSONEq(t, tc.body, string(body))
				identity := map[string]string{
					"X-XAI-Token-Auth": xai.CLITokenAuth, "X-Grok-Client-Version": version,
					"X-Grok-Client-Identifier": xai.CLIClientIdentifier, "X-Grok-Client-Mode": xai.CLIClientMode,
					"X-Authenticateresponse": "authenticate-response",
				}
				if tc.cli {
					for key, value := range identity {
						require.Equal(t, []string{value}, req.Header.Values(key), key)
					}
					require.Equal(t, xai.CLIUserAgent(version), req.UserAgent())
				} else {
					for key := range identity {
						require.Empty(t, req.Header.Values(key), key)
					}
					require.Equal(t, fixtureUA, req.UserAgent())
				}
				return &http.Response{
					StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
					Body: io.NopCloser(strings.NewReader(tc.response)), Request: req,
				}, nil
			})
			fixture := grokMediaTransportFixture{t: t, service: upstream, entry: entry, id: account.ID, url: tc.wantURL}
			gateway := service.NewOpenAIGatewayService(nil, nil, nil, nil, nil, nil, nil, cfg,
				nil, nil, nil, nil, nil, fixture, nil, nil, nil, nil, nil, nil, nil, nil)
			gateway.SetGrokTokenProvider(service.NewGrokTokenProvider(nil, nil))
			response := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(response)
			c.Request = httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			c.Request.Header.Set("Content-Type", "application/json")
			result, err := gateway.ForwardGrokMedia(c.Request.Context(), c, account, tc.endpoint, "", []byte(tc.body), "application/json")
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, tc.endpoint.IsVideoCreationRequest(), result.GrokMediaBuffered)
			if result.GrokMediaBuffered {
				require.Empty(t, response.Body.String())
				require.NoError(t, gateway.CommitBufferedGrokMediaResponse(c, result))
			}
			require.Equal(t, http.StatusOK, response.Code)
			require.JSONEq(t, tc.response, response.Body.String())
			require.Equal(t, 1, calls)
		})
	}
}
