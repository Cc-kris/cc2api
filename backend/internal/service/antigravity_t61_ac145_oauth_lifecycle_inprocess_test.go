//go:build unit

package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/stretchr/testify/require"
)

// The Antigravity OAuth client builds its own http.Client without a Transport,
// so every exchange lands on the package-level default transport. Swapping it
// keeps the token and loadCodeAssist calls in process with no socket opened.
const antigravityLifecycleProjectResponse = `{"cloudaicompanionProject":"project-refreshed","currentTier":{"id":"g1-pro-tier","name":"Pro"}}`

type antigravityLifecycleTransport struct {
	mu              sync.Mutex
	tokenStatus     int
	tokenBody       string
	tokenRequests   int
	projectRequests int
	lastTokenForm   url.Values
}

func (rt *antigravityLifecycleTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()

	switch {
	case req.Method == http.MethodPost && req.URL.String() == antigravity.TokenURL:
		rt.tokenRequests++
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		form, err := url.ParseQuery(string(raw))
		if err != nil {
			return nil, err
		}
		rt.lastTokenForm = form
		return antigravityLifecycleResponse(req, rt.tokenStatus, rt.tokenBody), nil
	case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/v1internal:loadCodeAssist"):
		rt.projectRequests++
		return antigravityLifecycleResponse(req, http.StatusOK, antigravityLifecycleProjectResponse), nil
	default:
		return nil, fmt.Errorf("unexpected antigravity lifecycle request: %s %s", req.Method, req.URL)
	}
}

func antigravityLifecycleResponse(req *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

func installAntigravityLifecycleTransport(t *testing.T, transport http.RoundTripper) {
	t.Helper()
	original := http.DefaultTransport
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = original })
}

// antigravityLifecycleRepo mirrors the persisted temp-unschedulable window back
// onto the stored row, the way the refresh worker would read it from the DB.
type antigravityLifecycleRepo struct {
	*tokenRefreshAccountRepo
}

func (r *antigravityLifecycleRepo) SetTempUnschedulable(ctx context.Context, id int64, until time.Time, reason string) error {
	err := r.tokenRefreshAccountRepo.SetTempUnschedulable(ctx, id, until, reason)
	if account := r.accountsByID[id]; account != nil {
		value := until
		account.TempUnschedulableUntil = &value
		account.TempUnschedulableReason = reason
	}
	return err
}

// TestAntigravityT61AC145OAuthLifecycle_InProcessRefreshAfter401 walks the
// normal AC145 lifecycle through the production components: a synthetic
// upstream 401 marks an unexpired account for forced refresh, the real
// AntigravityTokenRefresher drives the real OAuth service over an in-process
// transport, and the resulting token is the one the next acquisition returns.
// The terminal subtest replays the same path with an invalid_grant response.
func TestAntigravityT61AC145OAuthLifecycle_InProcessRefreshAfter401(t *testing.T) {
	const (
		originalAccessToken  = "fixture-original-access-token"
		originalRefreshToken = "fixture-original-refresh-token"
		refreshedAccessToken = "fixture-refreshed-access-token"
		rotatedRefreshToken  = "fixture-rotated-refresh-token"
		fixtureClientSecret  = "fixture-antigravity-client-secret"
	)

	// The OAuth package reads the secret at initialization, before t.Setenv can run.
	if os.Getenv(antigravity.AntigravityOAuthClientSecretEnv) != fixtureClientSecret {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAntigravityT61AC145OAuthLifecycle_InProcessRefreshAfter401$", "-test.v")
		cmd.Env = append(os.Environ(), antigravity.AntigravityOAuthClientSecretEnv+"="+fixtureClientSecret)
		output, err := cmd.CombinedOutput()
		t.Logf("%s", output)
		require.NoError(t, err)
		return
	}

	for _, tc := range []struct {
		name        string
		tokenStatus int
		tokenBody   string
	}{
		{
			name:        "success",
			tokenStatus: http.StatusOK,
			tokenBody: `{"access_token":"` + refreshedAccessToken + `","refresh_token":"` + rotatedRefreshToken +
				`","expires_in":3600,"token_type":"Bearer"}`,
		},
		{
			name:        "terminal invalid_grant",
			tokenStatus: http.StatusBadRequest,
			tokenBody:   `{"error":"invalid_grant","error_description":"fixture refresh token revoked"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport := &antigravityLifecycleTransport{tokenStatus: tc.tokenStatus, tokenBody: tc.tokenBody}
			installAntigravityLifecycleTransport(t, transport)

			account := &Account{
				ID:          61145,
				Name:        "antigravity-lifecycle",
				Platform:    PlatformAntigravity,
				Type:        AccountTypeOAuth,
				Status:      StatusActive,
				Schedulable: true,
				Credentials: map[string]any{
					"access_token":  originalAccessToken,
					"refresh_token": originalRefreshToken,
					"expires_at":    time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339),
					"project_id":    "project-original",
				},
				// Keep the background privacy hook off the fixture transport.
				Extra: map[string]any{"privacy_mode": AntigravityPrivacySet},
			}
			repo := &antigravityLifecycleRepo{tokenRefreshAccountRepo: &tokenRefreshAccountRepo{
				mockAccountRepoForGemini: mockAccountRepoForGemini{accountsByID: map[int64]*Account{account.ID: account}},
			}}
			invalidator := &tokenCacheInvalidatorRecorder{}
			cfg := &config.Config{TokenRefresh: config.TokenRefreshConfig{MaxRetries: 1, RetryBackoffSeconds: 0}}
			limiter := NewRateLimitService(repo, nil, cfg, nil, nil)
			limiter.SetTokenCacheInvalidator(invalidator)
			oauthService := NewAntigravityOAuthService(nil)
			t.Cleanup(oauthService.Stop)
			refresher := NewAntigravityTokenRefresher(oauthService)

			require.False(t, refresher.NeedsRefresh(account, 0), "unexpired account must not refresh before the 401")

			shouldDisable := limiter.HandleUpstreamError(
				context.Background(),
				account,
				http.StatusUnauthorized,
				http.Header{},
				[]byte(`{"error":{"message":"fixture unauthorized"}}`),
			)
			require.True(t, shouldDisable)
			require.True(t, refresher.NeedsRefresh(account, 0), "401 must force a refresh before expiry")
			require.Equal(t, true, account.Extra[antigravityForceTokenRefreshExtraKey])
			require.Equal(t, "401_invalid", account.Extra[antigravityForceTokenRefreshReasonExtraKey])
			require.NotNil(t, account.TempUnschedulableUntil, "401 must park the account for the refresh worker")
			require.Zero(t, repo.setErrorCalls, "401 leaves the account active")
			require.Zero(t, transport.tokenRequests, "401 handling must not exchange the refresh token")
			require.Equal(t, originalAccessToken, account.GetCredential("access_token"), "401 handling must not rewrite credentials")

			refreshService := NewTokenRefreshService(repo, nil, nil, nil, oauthService, invalidator, nil, cfg, nil)
			refreshService.SetRefreshAPI(NewOAuthRefreshAPI(repo, nil))
			err := refreshService.refreshWithRetryWithRateGate(context.Background(), account, refresher, refresher, 0, nil)

			if tc.tokenStatus == http.StatusOK {
				require.NoError(t, err)
				require.Equal(t, 1, transport.tokenRequests, "one exchange for the forced refresh")
				require.Equal(t, 1, transport.projectRequests, "one loadCodeAssist after the exchange")
				require.Equal(t, "refresh_token", transport.lastTokenForm.Get("grant_type"))
				require.Equal(t, originalRefreshToken, transport.lastTokenForm.Get("refresh_token"))
				require.NotEmpty(t, transport.lastTokenForm.Get("client_id"))
				require.Equal(t, fixtureClientSecret, transport.lastTokenForm.Get("client_secret"))

				require.Equal(t, 1, repo.updateCredentialsCalls)
				require.Equal(t, refreshedAccessToken, account.GetCredential("access_token"))
				require.Equal(t, rotatedRefreshToken, account.GetCredential("refresh_token"), "new refresh token wins")
				require.Equal(t, "project-refreshed", account.GetCredential("project_id"))
				expiresAt := account.GetCredentialAsTime("expires_at")
				require.NotNil(t, expiresAt)
				require.True(t, time.Until(*expiresAt) > 50*time.Minute, "expires_at must be renewed from the exchange")
				require.False(t, refresher.NeedsRefresh(account, 0), "cleared marker must not force another refresh")

				require.Equal(t, false, account.Extra[antigravityForceTokenRefreshExtraKey])
				require.Equal(t, map[string]any{
					antigravityForceTokenRefreshExtraKey:       false,
					antigravityForceTokenRefreshReasonExtraKey: "",
					antigravityForceTokenRefreshAtExtraKey:     "",
				}, repo.lastExtraUpdates)
				require.Equal(t, 1, repo.clearTempCalls, "successful refresh restores schedulability")
				require.Zero(t, repo.setErrorCalls)
				require.Contains(t, invalidator.accounts, account)

				// Next token acquisition uses the real provider and the renewed credentials.
				provider := NewAntigravityTokenProvider(repo, nil, oauthService)
				provider.SetRefreshAPI(NewOAuthRefreshAPI(repo, nil), refresher)
				token, tokenErr := provider.GetAccessToken(context.Background(), account)
				require.NoError(t, tokenErr)
				require.Equal(t, refreshedAccessToken, token)
				require.Equal(t, 1, transport.tokenRequests, "renewed unexpired token must be reused without another exchange")
				return
			}

			require.Error(t, err)
			var permanentErr *accountPermanentRefreshError
			require.ErrorAs(t, err, &permanentErr, "invalid_grant must be classified as a permanent refresh error")
			require.Equal(t, 1, transport.tokenRequests, "invalid_grant is terminal and must not be retried")
			require.Zero(t, transport.projectRequests)
			require.Equal(t, 1, repo.setErrorCalls)
			require.Contains(t, repo.lastErrorMessage, "non-retryable")
			require.Zero(t, repo.updateCredentialsCalls, "failed refresh must not persist credentials")
			require.Equal(t, originalAccessToken, account.GetCredential("access_token"))
			require.Equal(t, originalRefreshToken, account.GetCredential("refresh_token"))
			require.Equal(t, false, account.Extra[antigravityForceTokenRefreshExtraKey])
			require.Equal(t, false, repo.lastExtraUpdates[antigravityForceTokenRefreshExtraKey])
			require.False(t, refresher.NeedsRefresh(account, 0), "terminal failure clears the force-refresh marker")
			require.Contains(t, invalidator.accounts, account)
		})
	}
}
