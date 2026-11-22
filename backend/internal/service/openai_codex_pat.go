package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// OpenAIAuthModePersonalAccessToken marks an OpenAI OAuth-typed account whose
// credential is a Codex personal access token (at-* token) rather than an
// OAuth refresh-token session.
const OpenAIAuthModePersonalAccessToken = "personalAccessToken"

const (
	openAIAuthModeCredentialKey       = "auth_mode"
	openAIAuthModeLegacyCredentialKey = "openai_auth_mode"
)

// openAICodexPATWhoamiURL is the fixed official PAT identity endpoint. It is a
// constant on purpose: the validator never takes a URL from configuration or
// from the request.
const openAICodexPATWhoamiURL = "https://auth.openai.com/api/accounts/v1/user-auth-credential/whoami"

const (
	openAICodexPATMaxResponseBytes = 64 * 1024
	openAICodexPATTimeout          = 20 * time.Second
	openAICodexPATTokenPrefix      = "at-"
)

// openAIPersonalAccessTokenOAuthCredentialKeys are OAuth-session fields that do
// not belong on a PAT account and are removed during normalization.
var openAIPersonalAccessTokenOAuthCredentialKeys = [...]string{
	"refresh_token",
	"id_token",
	"expires_at",
	"expires_in",
	"client_id",
}

func isOpenAIPersonalAccessTokenAuthMode(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "personalaccesstoken", "personal_access_token":
		return true
	default:
		return false
	}
}

// IsOpenAIPersonalAccessToken reports whether the account is an OpenAI OAuth-typed
// account explicitly marked as a PAT. Any other platform or account type is false,
// even if its credentials carry the marker.
func (a *Account) IsOpenAIPersonalAccessToken() bool {
	if a == nil || !a.IsOpenAIOAuth() {
		return false
	}
	return isOpenAIPersonalAccessTokenAuthMode(a.GetCredential(openAIAuthModeCredentialKey)) ||
		isOpenAIPersonalAccessTokenAuthMode(a.GetCredential(openAIAuthModeLegacyCredentialKey))
}

// CodexPATWhoami is the validated identity returned for a Codex PAT.
type CodexPATWhoami struct {
	Email                 string
	ChatGPTUserID         string
	ChatGPTAccountID      string
	PlanType              string
	ChatGPTAccountFedRAMP bool
}

type openAICodexPATWhoamiResponse struct {
	Email                   string `json:"email"`
	ChatGPTUserID           string `json:"chatgpt_user_id"`
	ChatGPTAccountID        string `json:"chatgpt_account_id"`
	ChatGPTPlanType         string `json:"chatgpt_plan_type"`
	ChatGPTAccountIsFedRAMP *bool  `json:"chatgpt_account_is_fedramp"`
}

// CodexPATValidator checks a Codex PAT against the fixed whoami endpoint. The
// caller supplies the RoundTripper, so tests can inject an in-process fake.
type CodexPATValidator struct {
	client *http.Client
}

// NewCodexPATValidator returns a validator that sends requests through transport.
// A nil transport is rejected instead of falling back to the default transport,
// so no caller can reach the network by accident.
func NewCodexPATValidator(transport http.RoundTripper) (*CodexPATValidator, error) {
	if transport == nil {
		return nil, errors.New("codex PAT validator requires a transport")
	}
	return &CodexPATValidator{
		client: &http.Client{
			Transport: transport,
			Timeout:   openAICodexPATTimeout,
			// Redirects are not followed. The 3xx response is reported as a failure.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

// Validate sends the token to the fixed whoami endpoint and returns the identity.
// Error messages never include the token or the upstream response body.
func (v *CodexPATValidator) Validate(ctx context.Context, accessToken string) (*CodexPATWhoami, error) {
	accessToken = strings.TrimSpace(accessToken)
	if accessToken == "" {
		return nil, infraerrors.New(http.StatusBadRequest, "OPENAI_CODEX_PAT_REQUIRED", "access token is required")
	}
	if !strings.HasPrefix(accessToken, openAICodexPATTokenPrefix) {
		return nil, infraerrors.New(http.StatusBadRequest, "OPENAI_CODEX_PAT_INVALID_PREFIX", "Codex personal access token must start with at-")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, openAICodexPATWhoamiURL, nil)
	if err != nil {
		return nil, infraerrors.New(http.StatusInternalServerError, "OPENAI_CODEX_PAT_REQUEST_FAILED", "failed to build validation request")
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")
	// Same originator and user agent as the upstream PAT validator (32df33a1c).
	req.Header.Set("originator", "codex_cli_rs")
	req.Header.Set("user-agent", codexCLIUserAgent)

	resp, err := v.client.Do(req)
	if err != nil {
		return nil, infraerrors.New(http.StatusBadGateway, "OPENAI_CODEX_PAT_VALIDATE_FAILED", "failed to validate Codex personal access token")
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, infraerrors.New(http.StatusBadRequest, "OPENAI_CODEX_PAT_INVALID", "Codex personal access token is invalid or expired")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, infraerrors.New(http.StatusBadGateway, "OPENAI_CODEX_PAT_VALIDATE_FAILED", "Codex personal access token validation failed")
	}

	// Read one byte past the cap so an oversized entity is detected, not truncated.
	raw, err := io.ReadAll(io.LimitReader(resp.Body, openAICodexPATMaxResponseBytes+1))
	if err != nil {
		return nil, infraerrors.New(http.StatusBadGateway, "OPENAI_CODEX_PAT_VALIDATE_FAILED", "failed to read Codex personal access token validation response")
	}
	if len(raw) > openAICodexPATMaxResponseBytes {
		return nil, infraerrors.New(http.StatusBadGateway, "OPENAI_CODEX_PAT_RESPONSE_INVALID", "Codex personal access token validation response is too large")
	}
	// json.Unmarshal rejects trailing data after the first value, so a second
	// JSON document in the same body is an error.
	var body openAICodexPATWhoamiResponse
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, infraerrors.New(http.StatusBadGateway, "OPENAI_CODEX_PAT_RESPONSE_INVALID", "invalid Codex personal access token validation response")
	}
	return codexPATWhoamiFromResponse(body)
}

func codexPATWhoamiFromResponse(body openAICodexPATWhoamiResponse) (*CodexPATWhoami, error) {
	fields := map[string]string{
		"email":              body.Email,
		"chatgpt_user_id":    body.ChatGPTUserID,
		"chatgpt_account_id": body.ChatGPTAccountID,
		"chatgpt_plan_type":  body.ChatGPTPlanType,
	}
	for _, key := range []string{"email", "chatgpt_user_id", "chatgpt_account_id", "chatgpt_plan_type"} {
		if strings.TrimSpace(fields[key]) == "" {
			return nil, infraerrors.New(http.StatusBadGateway, "OPENAI_CODEX_PAT_RESPONSE_INVALID", "Codex personal access token validation response is missing "+key)
		}
	}
	// A nil pointer means the field was absent. A present false is a valid value.
	if body.ChatGPTAccountIsFedRAMP == nil {
		return nil, infraerrors.New(http.StatusBadGateway, "OPENAI_CODEX_PAT_RESPONSE_INVALID", "Codex personal access token validation response is missing chatgpt_account_is_fedramp")
	}
	return &CodexPATWhoami{
		Email:                 strings.TrimSpace(body.Email),
		ChatGPTUserID:         strings.TrimSpace(body.ChatGPTUserID),
		ChatGPTAccountID:      strings.TrimSpace(body.ChatGPTAccountID),
		PlanType:              strings.TrimSpace(body.ChatGPTPlanType),
		ChatGPTAccountFedRAMP: *body.ChatGPTAccountIsFedRAMP,
	}, nil
}

// NormalizeOpenAIPersonalAccessTokenCredentials removes OAuth-only fields from a
// PAT account's credentials and sets the PAT markers. It only changes maps that
// belong to an OpenAI OAuth account. Any other account, including a non-OpenAI
// OAuth account that happens to carry the marker, is returned unchanged.
func NormalizeOpenAIPersonalAccessTokenCredentials(account *Account, credentials map[string]any) map[string]any {
	if credentials == nil || account == nil || !account.IsOpenAIOAuth() {
		return credentials
	}
	if !isOpenAIPersonalAccessTokenAuthMode(patCredentialString(credentials[openAIAuthModeCredentialKey])) &&
		!isOpenAIPersonalAccessTokenAuthMode(patCredentialString(credentials[openAIAuthModeLegacyCredentialKey])) &&
		!account.IsOpenAIPersonalAccessToken() {
		return credentials
	}

	for _, key := range openAIPersonalAccessTokenOAuthCredentialKeys {
		delete(credentials, key)
	}
	credentials[openAIAuthModeCredentialKey] = OpenAIAuthModePersonalAccessToken
	credentials[openAIAuthModeLegacyCredentialKey] = "personal_access_token"
	credentials["token_type"] = "Bearer"
	return credentials
}

func patCredentialString(value any) string {
	if s, ok := value.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}
