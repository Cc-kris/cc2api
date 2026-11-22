package repository

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type grokAC64ProbeAccountRepo struct {
	service.AccountRepository
	account          *service.Account
	observations     int
	credentialWrites int
}

func (r *grokAC64ProbeAccountRepo) GetByID(_ context.Context, id int64) (*service.Account, error) {
	if id != r.account.ID {
		return nil, nil
	}
	return r.account, nil
}

func (r *grokAC64ProbeAccountRepo) UpdateGrokOAuthCredentialsIfUnchanged(_ context.Context, id int64, expected map[string]any, proxyID *int64, next map[string]any) (bool, error) {
	if id != r.account.ID || !reflect.DeepEqual(proxyID, r.account.ProxyID) || !reflect.DeepEqual(expected, r.account.Credentials) {
		return false, nil
	}
	updated := *r.account
	updated.Credentials = next
	r.account = &updated
	r.credentialWrites++
	return true, nil
}

type grokAC64ProbeOAuthClient struct {
	service.GrokOAuthClient
	refresh func(refreshToken, proxyURL, clientID string) (*xai.TokenResponse, error)
}

func (c grokAC64ProbeOAuthClient) RefreshToken(_ context.Context, refreshToken, proxyURL, clientID string) (*xai.TokenResponse, error) {
	return c.refresh(refreshToken, proxyURL, clientID)
}

func (r *grokAC64ProbeAccountRepo) RecordGrokQuotaProbeObservation(_ context.Context, _ int64, _ service.GrokQuotaProbeObservation) (bool, error) {
	r.observations++
	return true, nil
}

// The guard rules out any fallback to a real client if the destination or
// profile regresses. The final request still goes through the production Do.
type grokAC64ProbeUpstream struct {
	service.HTTPUpstream
	t       *testing.T
	wantURL string
	id      int64
}

func (f grokAC64ProbeUpstream) Do(req *http.Request, proxy string, id int64, concurrency int) (*http.Response, error) {
	f.t.Helper()
	if req.URL.String() != f.wantURL || req.Method != http.MethodPost || proxy != "" || id != f.id || concurrency != 1 ||
		service.HTTPUpstreamProfileFromContext(req.Context()) != service.HTTPUpstreamProfileDefault || !service.HTTPUpstreamRedirectsDisabled(req.Context()) {
		f.t.Error("unexpected Grok probe/account test route, profile, or account")
		return nil, errors.New("request rejected by fixture")
	}
	return f.HTTPUpstream.Do(req, proxy, id, concurrency)
}

func (f grokAC64ProbeUpstream) DoWithTLS(*http.Request, string, int64, int, *tlsfingerprint.Profile) (*http.Response, error) {
	f.t.Helper()
	f.t.Error("Grok probe/account test must use ordinary Do")
	return nil, errors.New("request rejected by fixture")
}

func TestGrokAC64ProbeAndAccountTestUseDestinationScopedCLIIdentity(t *testing.T) {
	const token = "fixture-ac64-probe-access"
	const staleToken = "fixture-ac64-probe-stale-access"
	const refreshToken = "fixture-ac64-probe-refresh"
	const rotatedRefresh = "fixture-ac64-probe-rotated-refresh"
	const clientID = "fixture-ac64-probe-client"
	const version = "1.2.0"
	const overrideUA = "fixture-account-test/1.0"
	t.Setenv(xai.CLIVersionEnv, version)
	for _, host := range []struct {
		name, base string
		cli        bool
	}{
		{"exact_cli", xai.DefaultCLIBaseURL, true},
		{"official_api", xai.DefaultBaseURL, false},
		{"lookalike", "https://cli-chat-proxy.grok.com.fixture.invalid/v1", false},
	} {
		for _, probe := range []bool{true, false} {
			name := host.name + "/account_test"
			if probe {
				name = host.name + "/probe"
			}
			t.Run(name, func(t *testing.T) {
				cfg := &config.Config{}
				cfg.Gateway.ResponseHeaderTimeout = 71
				cfg.Gateway.GrokResponseHeaderTimeout = 17
				account := &service.Account{
					ID: 6411, Platform: service.PlatformGrok, Type: service.AccountTypeOAuth,
					Status: service.StatusActive, Schedulable: true, Concurrency: 1,
					Credentials: map[string]any{
						"access_token": token, "refresh_token": refreshToken, "base_url": host.base, "client_id": clientID,
						"expires_at":              time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339),
						"header_override_enabled": true, "header_overrides": map[string]any{"user-agent": overrideUA},
					},
				}
				repo := &grokAC64ProbeAccountRepo{account: account}
				provider := service.NewGrokTokenProvider(repo, nil)
				refreshCalls := 0
				if probe {
					// Expire only the active probe's token. The production provider must
					// finish the request-path refresh and CAS before calling Responses.
					account.Credentials["access_token"] = staleToken
					account.Credentials["expires_at"] = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
					oauth := service.NewGrokOAuthService(nil, grokAC64ProbeOAuthClient{refresh: func(gotRefreshToken, proxyURL, gotClientID string) (*xai.TokenResponse, error) {
						refreshCalls++
						if gotRefreshToken != refreshToken || proxyURL != "" || gotClientID != clientID {
							return nil, errors.New("unexpected Grok refresh arguments")
						}
						return &xai.TokenResponse{AccessToken: token, RefreshToken: rotatedRefresh, ExpiresIn: 7200}, nil
					}})
					t.Cleanup(oauth.Stop)
					provider.SetRefreshAPI(service.NewOAuthRefreshAPI(repo, nil), service.NewGrokTokenRefresher(oauth))
				}
				upstream := NewHTTPUpstream(cfg).(*httpUpstreamService)
				entry, err := upstream.getClientEntry("", account.ID, account.Concurrency, service.HTTPUpstreamProfileDefault, false, false)
				require.NoError(t, err)
				require.Equal(t, 71*time.Second, entry.client.Transport.(*http.Transport).ResponseHeaderTimeout)
				calls := 0
				wantURL := host.base + "/responses"
				entry.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
					calls++
					// ProbeUsage runs this transport inside a singleflight goroutine.
					// Report assertions without calling FailNow from that goroutine.
					assert.Equal(t, wantURL, req.URL.String())
					assert.Equal(t, "Bearer "+token, req.Header.Get("Authorization"))
					assert.Equal(t, "application/json", req.Header.Get("Content-Type"))
					assert.Equal(t, "application/json, text/event-stream", req.Header.Get("Accept"))
					body, err := io.ReadAll(req.Body)
					assert.NoError(t, err)
					assert.NoError(t, req.Body.Close())
					assert.Equal(t, "grok-4.5", gjson.GetBytes(body, "model").String())
					assert.True(t, gjson.GetBytes(body, "stream").Bool())
					identity := map[string]string{
						"X-XAI-Token-Auth": xai.CLITokenAuth, "X-Grok-Client-Version": version,
						"X-Grok-Client-Identifier": xai.CLIClientIdentifier, "X-Grok-Client-Mode": xai.CLIClientMode,
						"X-Authenticateresponse": "authenticate-response",
					}
					for key, value := range identity {
						if host.cli {
							assert.Equal(t, []string{value}, req.Header.Values(key), key)
						} else {
							assert.Empty(t, req.Header.Values(key), key)
						}
					}
					if host.cli {
						assert.Equal(t, xai.CLIUserAgent(version), req.UserAgent())
					} else {
						assert.Equal(t, overrideUA, req.UserAgent())
					}
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}},
						Body: io.NopCloser(strings.NewReader("data: {\"type\":\"response.output_text.delta\",\"delta\":\"fixture\"}\n\ndata: {\"type\":\"response.completed\"}\n\n")), Request: req}, nil
				})
				fixture := grokAC64ProbeUpstream{HTTPUpstream: upstream, t: t, wantURL: wantURL, id: account.ID}
				if probe {
					result, err := service.NewGrokQuotaService(repo, nil, provider, fixture, cfg).ProbeUsage(t.Context(), account.ID)
					require.NoError(t, err)
					require.Equal(t, "active_probe", result.Source)
					require.Equal(t, http.StatusOK, result.StatusCode)
					require.True(t, result.Persisted)
					require.Equal(t, 1, repo.observations)
					require.Equal(t, 1, refreshCalls)
					require.Equal(t, 1, repo.credentialWrites)
					require.Equal(t, token, repo.account.GetCredential("access_token"))
					require.Equal(t, rotatedRefresh, repo.account.GetCredential("refresh_token"))
					require.Equal(t, host.base, repo.account.GetCredential("base_url"))
				} else {
					svc := service.NewAccountTestService(repo, nil, nil, provider, nil, fixture, cfg, nil)
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/admin/accounts/6411/test", nil)
					require.NoError(t, svc.TestAccountConnection(c, account.ID, "", "", service.AccountTestModeDefault))
					require.Contains(t, rec.Body.String(), `"type":"test_complete"`)
					require.NotContains(t, rec.Body.String(), token)
					require.Zero(t, repo.observations)
				}
				require.Equal(t, 1, calls)
			})
		}
	}
}
