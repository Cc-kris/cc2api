//go:build unit

package service

import (
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/stretchr/testify/require"
)

// grokCatalogBackgroundRequest is the request snapshot taken at the
// DoWithTLS boundary, the same call the background refresh makes.
type grokCatalogBackgroundRequest struct {
	scheme, host, path string
	header             http.Header
	redirectsDisabled  bool
	profile            *tlsfingerprint.Profile
}

// grokCatalogBackgroundCapture records each background /models request before
// it is answered by the existing models fake.
type grokCatalogBackgroundCapture struct {
	*grokCatalogModelsUpstream
	mu       sync.Mutex
	captured []grokCatalogBackgroundRequest
}

func (u *grokCatalogBackgroundCapture) DoWithTLS(req *http.Request, proxyURL string, accountID int64, conc int, profile *tlsfingerprint.Profile) (*http.Response, error) {
	u.mu.Lock()
	u.captured = append(u.captured, grokCatalogBackgroundRequest{
		scheme:            req.URL.Scheme,
		host:              req.URL.Host,
		path:              req.URL.Path,
		header:            req.Header.Clone(),
		redirectsDisabled: HTTPUpstreamRedirectsDisabled(req.Context()),
		profile:           profile,
	})
	u.mu.Unlock()
	return u.grokCatalogModelsUpstream.Do(req, proxyURL, accountID, conc)
}

// grokCatalogBackgroundFixture adds credentials to the shared OAuth fixture and
// routes its background /models request through the capture.
func grokCatalogBackgroundFixture(t *testing.T, accountID int64, credentials map[string]any) (*grokCatalogMemoryRepo, *grokCatalogBackgroundCapture, *GrokQuotaService) {
	t.Helper()
	repo, upstream, svc := newGrokCatalogRefreshFixture(t, accountID)
	repo.mu.Lock()
	for key, value := range credentials {
		repo.account.Credentials[key] = value
	}
	repo.mu.Unlock()
	capture := &grokCatalogBackgroundCapture{grokCatalogModelsUpstream: upstream}
	svc.httpUpstream = capture
	return repo, capture, svc
}

// grokCatalogBackgroundCredentials carries the identity and header-override
// inputs. Both the trusted CLI and the operator relay receive the same values,
// so any difference in output comes from the destination alone.
func grokCatalogBackgroundCredentials(baseURL string) map[string]any {
	credentials := map[string]any{
		"sub":                     "synthetic-subject",
		"email":                   "synthetic-address@example.invalid",
		"header_override_enabled": true,
		"header_overrides": map[string]any{
			"x-userid":                 "override-userid",
			"x-email":                  "override-email",
			"x-grok-client-version":    "override-version",
			"x-grok-client-identifier": "override-identifier",
			"x-grok-client-mode":       "override-mode",
			"x-xai-token-auth":         "override-marker",
			"x-authenticateresponse":   "override-authenticate",
			"user-agent":               "override-agent",
			"x-tenant":                 "synthetic-tenant",
		},
	}
	if baseURL != "" {
		credentials["base_url"] = baseURL
	}
	return credentials
}

// t28HeaderFold returns the first value whose key matches name case-insensitively.
// Override keys keep their raw casing, so exact or canonical lookups can miss them.
func t28HeaderFold(h http.Header, name string) string {
	for key, values := range h {
		if strings.EqualFold(key, name) && len(values) > 0 {
			return values[0]
		}
	}
	return ""
}

// The background refresh sends the account bearer to the official CLI gateway
// with the full CLI identity and no redirects. The same request on an operator
// relay gets the bearer and override headers only.
func TestGrokCatalogBackgroundRequestScopesHeadersByDestination(t *testing.T) {
	const bearer = "access-token" // unexpired inert token from healthyGrokQuotaOAuthAccount

	t.Run("trusted_cli", func(t *testing.T) {
		repo, capture, svc := grokCatalogBackgroundFixture(t, 731, grokCatalogBackgroundCredentials(""))
		account := grokCatalogRefreshAccount(t, repo, 731)

		require.Equal(t, grokCatalogStatusSuccess, svc.refreshGrokCatalog(t.Context(), account, bearer, ""))
		require.Len(t, capture.captured, 1)
		got := capture.captured[0]

		require.Equal(t, "https", got.scheme)
		require.Equal(t, "cli-chat-proxy.grok.com", got.host)
		require.Equal(t, "/v1/models", got.path)
		require.True(t, got.redirectsDisabled, "background /models must not follow redirects")
		require.Nil(t, got.profile, "no TLS profile service is wired in this fixture")

		require.Equal(t, "Bearer "+bearer, t28HeaderFold(got.header, "Authorization"))

		version := xai.ResolveCLIVersion()
		require.Equal(t, xai.CLIUserAgent(version), t28HeaderFold(got.header, "User-Agent"), "CLI user agent replaces the override")
		require.Equal(t, version, t28HeaderFold(got.header, "X-Grok-Client-Version"), "CLI version replaces the override")
		require.Equal(t, xai.CLIClientIdentifier, t28HeaderFold(got.header, "X-Grok-Client-Identifier"))
		require.Equal(t, xai.CLIClientMode, t28HeaderFold(got.header, "X-Grok-Client-Mode"))
		require.Equal(t, "synthetic-subject", t28HeaderFold(got.header, "X-UserID"), "identity comes from the credential, not the override")
		require.Equal(t, "synthetic-address@example.invalid", t28HeaderFold(got.header, "X-Email"))
		require.Empty(t, t28HeaderFold(got.header, "X-XAI-Token-Auth"), "the transport adds the token marker, not this layer")
		require.Equal(t, "synthetic-tenant", t28HeaderFold(got.header, "X-Tenant"), "non-identity overrides still apply")
	})

	t.Run("operator_relay", func(t *testing.T) {
		repo, capture, svc := grokCatalogBackgroundFixture(t, 732, grokCatalogBackgroundCredentials("https://models.example.invalid/openai/v1"))
		account := grokCatalogRefreshAccount(t, repo, 732)

		require.Equal(t, grokCatalogStatusSuccess, svc.refreshGrokCatalog(t.Context(), account, bearer, ""))
		require.Len(t, capture.captured, 1)
		got := capture.captured[0]

		require.Equal(t, "https", got.scheme)
		require.Equal(t, "models.example.invalid", got.host, "the bearer goes only to the configured relay host")
		require.Equal(t, "/openai/v1/models", got.path)
		require.True(t, got.redirectsDisabled, "background /models must not follow redirects")

		require.Equal(t, "Bearer "+bearer, t28HeaderFold(got.header, "Authorization"))

		for _, name := range []string{"X-UserID", "X-Email", "X-Grok-Client-Version", "X-Grok-Client-Identifier", "X-Grok-Client-Mode", "X-XAI-Token-Auth", "X-AuthenticateResponse"} {
			require.Empty(t, t28HeaderFold(got.header, name), name+" is trusted-CLI-only and must not reach a relay")
		}
		require.Equal(t, "override-agent", t28HeaderFold(got.header, "User-Agent"), "relay keeps the operator's user agent override")
		require.Equal(t, "synthetic-tenant", t28HeaderFold(got.header, "X-Tenant"))
	})
}
