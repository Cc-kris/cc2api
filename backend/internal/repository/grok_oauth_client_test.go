//go:build unit

package repository

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/stretchr/testify/require"
)

func newGrokOAuthFakeClient(handler http.Handler) *grokOAuthClient {
	const tokenURL = "https://grok-oauth-fixture.invalid/oauth2/token"
	return &grokOAuthClient{
		tokenURL: tokenURL,
		transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.Body != nil {
				defer func() { _ = r.Body.Close() }()
			}
			if err := r.Context().Err(); err != nil {
				return nil, err
			}
			if r.Method != http.MethodPost || r.URL.String() != tokenURL {
				return nil, errors.New("unexpected Grok OAuth fixture request")
			}
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, r)
			response := recorder.Result()
			response.Request = r
			return response, nil
		}),
	}
}

func TestGrokOAuthClientExchangeAndRefreshUseFormFields(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPost, r.Method)
		require.NoError(t, r.ParseForm())
		require.Equal(t, "client-id", r.Form.Get("client_id"))

		switch r.Form.Get("grant_type") {
		case "authorization_code":
			require.Equal(t, "auth-code", r.Form.Get("code"))
			require.Equal(t, "http://127.0.0.1:56121/callback", r.Form.Get("redirect_uri"))
			require.Equal(t, "verifier", r.Form.Get("code_verifier"))
			require.Empty(t, r.Form.Get("code_challenge"))
			require.Empty(t, r.Form.Get("code_challenge_method"))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "exchange-access",
				"refresh_token": "exchange-refresh",
				"token_type":    "Bearer",
				"expires_in":    3600,
				"scope":         "openid api:access",
			})
		case "refresh_token":
			require.Equal(t, "refresh-token", r.Form.Get("refresh_token"))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "refresh-access",
				"refresh_token": "refresh-rotated",
				"token_type":    "Bearer",
				"expires_in":    7200,
			})
		default:
			http.Error(w, "unexpected grant_type", http.StatusBadRequest)
		}
	})

	client := newGrokOAuthFakeClient(handler)
	exchanged, err := client.ExchangeCode(context.Background(), "auth-code", "verifier", "http://127.0.0.1:56121/callback", "", "client-id")
	require.NoError(t, err)
	require.Equal(t, "exchange-access", exchanged.AccessToken)
	require.Equal(t, "exchange-refresh", exchanged.RefreshToken)
	require.Equal(t, int64(3600), exchanged.ExpiresIn)
	require.Equal(t, "openid api:access", exchanged.Scope)

	refreshed, err := client.RefreshToken(context.Background(), "refresh-token", "", "client-id")
	require.NoError(t, err)
	require.Equal(t, "refresh-access", refreshed.AccessToken)
	require.Equal(t, "refresh-rotated", refreshed.RefreshToken)
	require.Equal(t, int64(7200), refreshed.ExpiresIn)
}

func TestGrokOAuthClientRefreshForbiddenClassifiesOnlyExplicitEntitlement(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantReason string
	}{
		{name: "explicit entitlement", body: `{"error":"access_denied"}`, wantReason: "GROK_OAUTH_ENTITLEMENT_DENIED"},
		{name: "generic forbidden", body: `{"error":"forbidden"}`, wantReason: "GROK_OAUTH_TOKEN_REFRESH_FAILED"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(tt.body))
			})

			client := newGrokOAuthFakeClient(handler)
			_, err := client.RefreshToken(context.Background(), "refresh-token", "", "client-id")
			require.Error(t, err)
			require.Contains(t, strings.ToUpper(err.Error()), tt.wantReason)
		})
	}
}

func TestGrokOAuthClientStatusErrorRedactsSensitiveResponseBody(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","access_token":"access-secret","refresh_token":"refresh-secret","code_verifier":"verifier-secret"}`))
	})

	client := newGrokOAuthFakeClient(handler)
	_, err := client.RefreshToken(context.Background(), "refresh-secret", "", "client-id")
	require.Error(t, err)

	errText := err.Error()
	require.Contains(t, errText, "status 400")
	require.Contains(t, errText, "invalid_grant")
	require.NotContains(t, errText, "body:")
	require.NotContains(t, errText, "access-secret")
	require.NotContains(t, errText, "refresh-secret")
	require.NotContains(t, errText, "verifier-secret")
}

func TestGrokOAuthEntitlementDenialRequiresExplicitEvidence(t *testing.T) {
	t.Parallel()

	require.True(t, grokOAuthHasExplicitEntitlementDenial(`{"error":"access_denied"}`))
	require.True(t, grokOAuthHasExplicitEntitlementDenial(`{"code":"entitlement_denied"}`))
	require.True(t, grokOAuthHasExplicitEntitlementDenial(`{"message":"no active Grok subscription"}`))
	require.False(t, grokOAuthHasExplicitEntitlementDenial(`{"error":"forbidden","message":"request forbidden"}`))
	require.False(t, grokOAuthHasExplicitEntitlementDenial(`<html>403 Forbidden</html>`))
	require.False(t, grokOAuthHasExplicitEntitlementDenial(`{"error":"access_denied","message":"You have run out of credits"}`))
	require.False(t, grokOAuthHasExplicitEntitlementDenial(`{"code":"subscription_required","message":"included free usage exhausted"}`))
}

func TestNewGrokOAuthClient_UnvalidatedTokenURLFallsBackToDefault(t *testing.T) {
	// Without unsafe overrides, a random env TokenURL must not be used (fail-closed).
	t.Setenv(xai.EnvAllowUnsafeURLOverrides, "")
	t.Setenv(xai.EnvTokenURL, "https://evil.example/oauth/token")

	client := NewGrokOAuthClient().(*grokOAuthClient)
	require.Equal(t, xai.DefaultTokenURL, client.tokenURL)
}

// TestNewGrokOAuthClient_TokenURLOverrideResolution pins the AC40 clause
// "invalid token URL → official default only": empty, malformed, wrong-host and
// ForceQuery/trailing-"?" overrides all resolve to xai.DefaultTokenURL, while an
// exact official override is honored without the unsafe escape hatch.
func TestNewGrokOAuthClient_TokenURLOverrideResolution(t *testing.T) {
	tests := []struct {
		name      string
		env       string
		unsafe    string
		wantToken string
	}{
		{name: "empty env uses default", env: "", wantToken: xai.DefaultTokenURL},
		{name: "whitespace env uses default", env: "   ", wantToken: xai.DefaultTokenURL},
		{name: "unparseable env uses default", env: "not-a-url", wantToken: xai.DefaultTokenURL},
		{name: "plain http env uses default", env: "http://auth.x.ai/oauth2/token", wantToken: xai.DefaultTokenURL},
		{name: "foreign https host uses default", env: "https://evil.example/oauth/token", wantToken: xai.DefaultTokenURL},
		{name: "userinfo host uses default", env: "https://user:pass@auth.x.ai/oauth2/token", wantToken: xai.DefaultTokenURL},
		{name: "trailing question mark uses default", env: "https://auth.x.ai/oauth2/token?", wantToken: xai.DefaultTokenURL},
		{name: "query string uses default", env: "https://auth.x.ai/oauth2/token?aud=prod", wantToken: xai.DefaultTokenURL},
		{name: "fragment uses default", env: "https://auth.x.ai/oauth2/token#frag", wantToken: xai.DefaultTokenURL},
		{name: "official override is honored", env: xai.DefaultTokenURL, wantToken: xai.DefaultTokenURL},
		// Only the issuer host auth.x.ai is allowlisted for OAuth endpoints; any
		// other host (even an xAI one) fails closed to the official default.
		{name: "non issuer xAI host uses default", env: "https://accounts.x.ai/oauth2/token", wantToken: xai.DefaultTokenURL},
		{name: "unsafe override needs the flag", env: "http://127.0.0.1:8080/oauth2/token", wantToken: xai.DefaultTokenURL},
		{name: "unsafe override honored with flag", env: "http://127.0.0.1:8080/oauth2/token", unsafe: "true", wantToken: "http://127.0.0.1:8080/oauth2/token"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(xai.EnvAllowUnsafeURLOverrides, tt.unsafe)
			t.Setenv(xai.EnvTokenURL, tt.env)

			client := NewGrokOAuthClient().(*grokOAuthClient)
			require.Equal(t, tt.wantToken, client.tokenURL)
		})
	}
}

// TestGrokOAuthClientConvertSSOAppliesRepositoryDeadline proves the 120-second
// SSO conversion budget is enforced by the repository, on the outbound request
// context, using an in-process transport (no listener, no network). The virtual
// clock is the transport returning context.DeadlineExceeded as soon as the
// deadline is evaluated, so the test never sleeps for two minutes.
func TestGrokOAuthClientConvertSSOAppliesRepositoryDeadline(t *testing.T) {
	var (
		requests    int
		hasDeadline bool
		remaining   time.Duration
	)
	client := &grokOAuthClient{
		transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			requests++
			deadline, ok := r.Context().Deadline()
			hasDeadline = ok
			if ok {
				remaining = time.Until(deadline)
			}
			return nil, context.DeadlineExceeded
		}),
	}

	started := time.Now()
	_, err := client.ConvertSSOToBuild(context.Background(), "sso=fixture-sso-cookie", "")
	elapsed := time.Since(started)

	require.Error(t, err)
	require.Equal(t, 1, requests, "the per-instance transport must carry the first SSO request")
	require.True(t, hasDeadline, "repository must wrap SSO conversion in a deadline")
	require.InDelta(t, float64(xai.SSOConversionTimeout), float64(remaining), float64(2*time.Second),
		"deadline must be SSOConversionTimeout from now")
	require.Less(t, elapsed, 10*time.Second, "the deadline must come from the context, not a blocking wait")

	var appErr *infraerrors.ApplicationError
	require.ErrorAs(t, err, &appErr)
	require.EqualValues(t, http.StatusGatewayTimeout, appErr.Code)
	require.Equal(t, "GROK_SSO_TIMEOUT", appErr.Reason)
}

// TestGrokOAuthClientConvertSSOHonorsCallerCancellation keeps cancellation
// distinct from the 120s budget: a caller-cancelled context still surfaces as a
// timeout-class error and never reaches upstream.
func TestGrokOAuthClientConvertSSOHonorsCallerCancellation(t *testing.T) {
	var requests int
	client := &grokOAuthClient{
		transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			requests++
			remaining, _ := r.Context().Deadline()
			require.WithinDuration(t, time.Now().Add(xai.SSOConversionTimeout), remaining, 2*time.Second)
			return nil, context.Canceled
		}),
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := client.ConvertSSOToBuild(ctx, "fixture-sso-cookie", "")
	require.Error(t, err)
	require.Equal(t, 1, requests)
	require.Equal(t, "GROK_SSO_TIMEOUT", infraReason(err))
}

// TestGrokOAuthClientConvertSSOSucceedsThroughInProcessTransport exercises the
// whole device flow through the repository seam with synthetic responses only:
// the SSO cookie is seeded on the outbound request, the fake transport is used
// for every hop and the issued tokens are returned as-is.
func TestGrokOAuthClientConvertSSOSucceedsThroughInProcessTransport(t *testing.T) {
	const (
		accountsURL = "https://accounts.x.ai/"
		deviceURL   = "https://auth.x.ai/oauth2/device/code"
		verifyURL   = "https://auth.x.ai/oauth2/device/verify"
		approveURL  = "https://auth.x.ai/oauth2/device/approve"
		tokenURL    = "https://auth.x.ai/oauth2/token"
		verifyPage  = "https://auth.x.ai/device?user_code=ABCD-1234"
		consentURL  = "https://auth.x.ai/oauth2/device/consent?user_code=ABCD-1234"
		doneURL     = "https://auth.x.ai/oauth2/device/done"
	)

	var sawSSOCookie bool
	client := &grokOAuthClient{
		transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			deadline, ok := r.Context().Deadline()
			require.True(t, ok, "every SSO hop must carry the repository deadline")
			require.WithinDuration(t, time.Now().Add(xai.SSOConversionTimeout), deadline, 2*time.Second)
			if r.Body != nil {
				defer func() { _ = r.Body.Close() }()
			}
			if cookie := r.Header.Get("Cookie"); strings.Contains(cookie, "sso=fixture-sso-cookie") {
				sawSSOCookie = true
			}
			switch r.URL.String() {
			case accountsURL:
				return textResponse(r, http.StatusOK, "<html>accounts</html>"), nil
			case deviceURL:
				return jsonResponse(r, http.StatusOK, map[string]any{
					"device_code":               "device-code-1",
					"user_code":                 "ABCD-1234",
					"verification_uri_complete": verifyPage,
					"interval":                  1,
					"expires_in":                60,
				}), nil
			case verifyPage:
				return textResponse(r, http.StatusOK, "<html>verify</html>"), nil
			case verifyURL:
				return redirectResponse(r, http.StatusFound, consentURL), nil
			case consentURL:
				return textResponse(r, http.StatusOK, `<input type="hidden" name="consent_token" value="consent-1"/>`), nil
			case approveURL:
				return redirectResponse(r, http.StatusFound, doneURL), nil
			case doneURL:
				return textResponse(r, http.StatusOK, "<html>done</html>"), nil
			case tokenURL:
				return jsonResponse(r, http.StatusOK, map[string]any{
					"access_token":  "at-issued",
					"refresh_token": "rt-issued",
					"token_type":    "Bearer",
					"expires_in":    3600,
					"scope":         "openid api:access",
				}), nil
			default:
				return nil, errors.New("unexpected SSO fixture request: " + r.URL.String())
			}
		}),
	}

	token, err := client.ConvertSSOToBuild(context.Background(), "sso=fixture-sso-cookie", "")
	require.NoError(t, err)
	require.Equal(t, "at-issued", token.AccessToken)
	require.Equal(t, "rt-issued", token.RefreshToken)
	require.Equal(t, int64(3600), token.ExpiresIn)
	require.True(t, sawSSOCookie, "the SSO cookie must be replayed to xAI hosts")
}

func infraReason(err error) string {
	var appErr *infraerrors.ApplicationError
	if errors.As(err, &appErr) {
		return appErr.Reason
	}
	return ""
}

func textResponse(req *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}
}

func jsonResponse(req *http.Request, status int, payload map[string]any) *http.Response {
	encoded, _ := json.Marshal(payload)
	response := textResponse(req, status, string(encoded))
	response.Header.Set("Content-Type", "application/json")
	return response
}

func redirectResponse(req *http.Request, status int, location string) *http.Response {
	response := textResponse(req, status, "")
	response.Header.Set("Location", location)
	return response
}
