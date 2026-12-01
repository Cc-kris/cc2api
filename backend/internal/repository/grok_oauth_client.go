package repository

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	sharedhttp "github.com/Wei-Shaw/sub2api/internal/pkg/httpclient"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/imroc/req/v3"
)

type grokOAuthClient struct {
	tokenURL string
	// transport is a per-instance RoundTripper for tests. Nil in production,
	// which keeps the shared req client pool.
	transport http.RoundTripper
}

// newReqClient returns a fresh client for one token request. When a
// per-instance transport is set, it bypasses the shared client pool and
// the global http.DefaultTransport.
func (c *grokOAuthClient) newReqClient(proxyURL string) (*req.Client, error) {
	if c.transport == nil {
		return createGrokReqClient(proxyURL)
	}
	client := req.C().SetTimeout(60 * time.Second).SetRedirectPolicy(req.NoRedirectPolicy())
	client.GetClient().Transport = c.transport
	return client, nil
}

func NewGrokOAuthClient() service.GrokOAuthClient {
	tokenURL, err := xai.ValidatedTokenURL()
	if err != nil || tokenURL == "" {
		// Never send authorization codes or tokens to a raw, invalid override.
		tokenURL = xai.DefaultTokenURL
	}
	return &grokOAuthClient{tokenURL: tokenURL}
}

func (c *grokOAuthClient) ExchangeCode(ctx context.Context, code, codeVerifier, redirectURI, proxyURL, clientID string) (*xai.TokenResponse, error) {
	client, err := c.newReqClient(proxyURL)
	if err != nil {
		return nil, infraerrors.New(http.StatusBadGateway, "GROK_OAUTH_CLIENT_INIT_FAILED", "Could not initialize Grok OAuth HTTP client")
	}

	clientID = strings.TrimSpace(clientID)
	if clientID == "" {
		clientID = xai.EffectiveClientID()
	}

	formData := url.Values{}
	formData.Set("grant_type", "authorization_code")
	formData.Set("client_id", clientID)
	formData.Set("code", code)
	formData.Set("redirect_uri", xai.EffectiveRedirectURI(redirectURI))
	formData.Set("code_verifier", codeVerifier)

	var tokenResp xai.TokenResponse
	resp, err := client.R().
		SetContext(ctx).
		SetHeader("User-Agent", "sub2api-grok-oauth/1.0").
		SetFormDataFromValues(formData).
		SetSuccessResult(&tokenResp).
		Post(c.tokenURL)
	if err != nil {
		return nil, infraerrors.New(http.StatusBadGateway, "GROK_OAUTH_REQUEST_FAILED", "Grok OAuth request failed")
	}
	if !resp.IsSuccessState() {
		return nil, grokOAuthStatusError("GROK_OAUTH_TOKEN_EXCHANGE_FAILED", "token exchange failed", resp)
	}
	return &tokenResp, nil
}

func (c *grokOAuthClient) RefreshToken(ctx context.Context, refreshToken, proxyURL, clientID string) (*xai.TokenResponse, error) {
	client, err := c.newReqClient(proxyURL)
	if err != nil {
		return nil, infraerrors.New(http.StatusBadGateway, "GROK_OAUTH_CLIENT_INIT_FAILED", "Could not initialize Grok OAuth HTTP client")
	}

	clientID = strings.TrimSpace(clientID)
	if clientID == "" {
		clientID = xai.EffectiveClientID()
	}

	formData := url.Values{}
	formData.Set("grant_type", "refresh_token")
	formData.Set("client_id", clientID)
	formData.Set("refresh_token", refreshToken)

	var tokenResp xai.TokenResponse
	resp, err := client.R().
		SetContext(ctx).
		SetHeader("User-Agent", "sub2api-grok-oauth/1.0").
		SetFormDataFromValues(formData).
		SetSuccessResult(&tokenResp).
		Post(c.tokenURL)
	if err != nil {
		return nil, infraerrors.New(http.StatusBadGateway, "GROK_OAUTH_REQUEST_FAILED", "Grok OAuth request failed")
	}
	if !resp.IsSuccessState() {
		return nil, grokOAuthStatusError("GROK_OAUTH_TOKEN_REFRESH_FAILED", "token refresh failed", resp)
	}
	return &tokenResp, nil
}

func (c *grokOAuthClient) ConvertSSOToBuild(ctx context.Context, ssoToken, proxyURL string) (*xai.TokenResponse, error) {
	client, err := c.newSSOHTTPClient(proxyURL)
	if err != nil {
		return nil, infraerrors.New(http.StatusBadGateway, "GROK_SSO_CLIENT_INIT_FAILED", "Could not initialize Grok SSO HTTP client")
	}

	requestCtx, cancel := context.WithTimeout(ctx, xai.SSOConversionTimeout)
	defer cancel()
	tokenResp, err := xai.ConvertSSOToBuild(requestCtx, ssoToken, &xai.SSODeviceOptions{HTTPClient: client})
	if err != nil {
		return nil, grokSSOConversionError(err)
	}
	return tokenResp, nil
}

func createGrokReqClient(proxyURL string) (*req.Client, error) {
	return getSharedReqClient(reqClientOptions{
		ProxyURL:   proxyURL,
		Timeout:    60 * time.Second,
		NoRedirect: true,
	})
}

// newSSOHTTPClient mirrors createGrokSSOHTTPClient but honors the per-instance
// transport seam so SSO conversion can be exercised without a real network.
func (c *grokOAuthClient) newSSOHTTPClient(proxyURL string) (*http.Client, error) {
	if c.transport == nil {
		return createGrokSSOHTTPClient(proxyURL)
	}
	return &http.Client{
		Transport: c.transport,
		Timeout:   xai.SSOConversionTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

func createGrokSSOHTTPClient(proxyURL string) (*http.Client, error) {
	client, err := sharedhttp.GetClient(sharedhttp.Options{
		ProxyURL:              proxyURL,
		Timeout:               xai.SSOConversionTimeout,
		ResponseHeaderTimeout: 30 * time.Second,
	})
	if err != nil {
		return nil, err
	}
	clone := *client
	clone.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &clone, nil
}

func grokSSOConversionError(err error) error {
	if errors.Is(err, xai.ErrSSOUnauthorized) {
		return infraerrors.New(http.StatusUnauthorized, "GROK_SSO_UNAUTHORIZED", "Grok Web SSO cookie is invalid or expired")
	}
	if errors.Is(err, xai.ErrSSOAuthorizationDenied) {
		return infraerrors.New(http.StatusForbidden, "GROK_SSO_AUTHORIZATION_DENIED", "xAI device authorization was denied or expired")
	}
	var statusErr xai.SSOHTTPError
	if errors.As(err, &statusErr) {
		statusCode := http.StatusBadGateway
		if statusErr.Status == http.StatusForbidden {
			statusCode = http.StatusForbidden
		}
		return infraerrors.Newf(statusCode, "GROK_SSO_UPSTREAM_FAILED", "xAI SSO conversion failed: HTTP %d", statusErr.Status)
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return infraerrors.New(http.StatusGatewayTimeout, "GROK_SSO_TIMEOUT", "xAI SSO conversion timed out")
	}
	return infraerrors.New(http.StatusBadGateway, "GROK_SSO_CONVERSION_FAILED", "xAI SSO conversion failed")
}

func grokOAuthStatusError(code, message string, resp *req.Response) error {
	statusCode := http.StatusBadGateway
	errorCode := code
	upstreamStatus := 0
	body := ""
	if resp != nil {
		upstreamStatus = resp.StatusCode
		body = resp.String()
		if resp.StatusCode == http.StatusForbidden && grokOAuthHasExplicitEntitlementDenial(body) {
			statusCode = http.StatusForbidden
			errorCode = "GROK_OAUTH_ENTITLEMENT_DENIED"
		}
	}
	// Preserve only fixed classifier labels, never provider-controlled text.
	label := grokOAuthSafeErrorLabel(body)
	if label != "" {
		return infraerrors.Newf(statusCode, errorCode, "%s: status %d (%s)", message, upstreamStatus, label)
	}
	return infraerrors.Newf(statusCode, errorCode, "%s: status %d", message, upstreamStatus)
}

func grokOAuthSafeErrorLabel(body string) string {
	lower := strings.ToLower(body)
	for _, label := range []string{"invalid_grant", "invalid_refresh_token", "token_expired", "refresh_token_reused", "refresh_token_invalidated", "app_session_terminated", "invalid_client", "unauthorized_client", "invalid_scope", "unknown scope"} {
		if strings.Contains(lower, label) {
			return label
		}
	}
	return ""
}

func grokOAuthHasExplicitEntitlementDenial(body string) bool {
	lower := strings.ToLower(body)
	// A generic access_denied accompanying a credit-limit response is recoverable.
	for _, phrase := range []string{"spending limit", "run out of credits", "out of credits", "credits exhausted", "included free usage"} {
		if strings.Contains(lower, phrase) {
			return false
		}
	}
	compact := strings.NewReplacer(" ", "", "\n", "", "\r", "", "\t", "").Replace(lower)
	for _, field := range []string{"error", "code", "reason"} {
		for _, value := range []string{"access_denied", "entitlement_denied", "subscription_required", "no_active_subscription"} {
			if strings.Contains(compact, `"`+field+`":"`+value+`"`) {
				return true
			}
		}
	}
	return strings.Contains(lower, "entitlement denied") ||
		strings.Contains(lower, "subscription required") ||
		strings.Contains(lower, "no active grok subscription")
}
