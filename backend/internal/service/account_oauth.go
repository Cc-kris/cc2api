package service

import (
	"context"
	"errors"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// PAT and Agent Identity share the OAuth row type, but not the OAuth lifecycle.
func (a *Account) IsOpenAIUserOAuth() bool {
	return a != nil && a.IsOpenAIOAuth() && !a.IsOpenAIPersonalAccessToken() && !a.IsOpenAIAgentIdentity()
}

func (a *Account) EffectiveOpenAIPlanType() string {
	if !a.IsOpenAIUserOAuth() {
		return ""
	}
	if plan, _ := a.Extra["plan_type"].(string); strings.TrimSpace(plan) != "" {
		return strings.ToLower(strings.TrimSpace(plan))
	}
	return strings.ToLower(strings.TrimSpace(a.GetCredential("plan_type")))
}

func normalizePlanOverride(a *Account) error {
	value, present := a.Extra["plan_type"]
	if !present {
		return nil
	}
	plan, ok := value.(string)
	plan = strings.ToLower(strings.TrimSpace(plan))
	if value == nil || (ok && plan == "") {
		delete(a.Extra, "plan_type")
		return nil
	}
	if !a.IsOpenAIUserOAuth() {
		return infraerrors.BadRequest("PLAN_TYPE_NOT_ALLOWED", "plan_type requires an OpenAI OAuth account")
	}
	switch plan {
	case "free", "go", "plus", "pro", "team", "business", "enterprise", "edu", "abnormal":
		a.Extra["plan_type"] = plan
		return nil
	default:
		return infraerrors.BadRequest("INVALID_PLAN_TYPE", "invalid OpenAI plan_type")
	}
}

func (a *Account) CanApplyOAuthCredentials() bool {
	// Claude Cookie is an exchange method, not a stored account type. Both
	// full-scope and inference-only exchanges return OAuth TokenInfo.
	return a != nil && (a.IsOpenAIUserOAuth() || a.IsAnthropicOAuthOrSetupToken())
}

// Only these identity fields may be merged into both credentials and Extra.
func (a *Account) allowsOAuthIdentityField(key string) bool {
	switch key {
	case "email_address", "org_uuid", "account_uuid":
		return a.IsAnthropic()
	case "email", "organization_id":
		return a.IsOpenAI()
	default:
		return false
	}
}

// OAuth refresh errors can include an entire provider response, including
// unlabelled secrets. Only emit fixed classifications, never provider text.
func RefreshFailureSummary(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "token refresh timed out"
	}
	if errors.Is(err, context.Canceled) {
		return "token refresh canceled"
	}
	if err == nil {
		return "token refresh failed"
	}
	msg := strings.ToLower(err.Error())
	for _, code := range []string{"invalid_grant", "invalid_client", "invalid_scope", "unauthorized_client", "access_denied", "invalid_token", "refresh_token_reused", "invalid_rapt"} {
		if strings.Contains(msg, code) {
			return "OAuth authorization rejected: " + code
		}
	}
	switch {
	case strings.Contains(msg, "no refresh token"), strings.Contains(msg, "无可用的 refresh_token"):
		return "no refresh token available"
	case strings.Contains(msg, "non-oauth"):
		return "cannot refresh non-OAuth account"
	case strings.Contains(msg, "proxy unavailable"):
		return "OAuth proxy unavailable"
	case strings.Contains(msg, "timeout"):
		return "token refresh timed out"
	case strings.Contains(msg, "rate limit"), strings.Contains(msg, "status 429"):
		return "OAuth provider rate limited the request"
	default:
		return "token refresh failed; retry or reauthorize the account"
	}
}

// The repository compares the snapshot used for exchange with the row being
// updated. A concurrent rotation must not be overwritten by a stale response.
type oauthCredentialsWriter interface {
	SaveOAuthCredentials(ctx context.Context, existing *Account, credentials, extra map[string]any, invalidate func() error) error
}

var ErrOAuthCredentialsChanged = infraerrors.New(409, "OAUTH_CREDENTIALS_CHANGED", "account changed during authorization; reload and retry")
var errOAuthCache = infraerrors.ServiceUnavailable("OAUTH_CACHE_INVALIDATION_FAILED", "could not invalidate the account token cache")

func (s *adminServiceImpl) ApplyOAuthCredentials(ctx context.Context, account *Account, incoming, extra map[string]any, cache TokenCacheInvalidator) error {
	if account == nil || !account.CanApplyOAuthCredentials() {
		return infraerrors.BadRequest("OAUTH_APPLY_NOT_ALLOWED", "expected a Claude or OpenAI OAuth account")
	}

	patch := make(map[string]any)
	for key, value := range incoming {
		switch key {
		case "access_token", "refresh_token", "token_type", "scope", "expires_at", "expires_in":
		case "id_token", "client_id", "chatgpt_account_id", "chatgpt_user_id", "subscription_expires_at":
			if !account.IsOpenAI() {
				continue
			}
		default:
			if !account.allowsOAuthIdentityField(key) {
				continue
			}
		}
		if str, ok := value.(string); ok && strings.TrimSpace(str) != "" {
			patch[key] = strings.TrimSpace(str)
		} else if number, ok := value.(float64); ok && (key == "expires_at" || key == "expires_in") && number > 0 {
			patch[key] = number
		}
	}
	if accessToken, _ := patch["access_token"].(string); strings.TrimSpace(accessToken) == "" {
		return infraerrors.BadRequest("OAUTH_ACCESS_TOKEN_REQUIRED", "a nonempty access_token is required")
	}

	credentials := SanitizeStoredCredentials(MergeCredentials(account.Credentials, patch))
	tokenVersion := time.Now().UnixMilli()
	if previousVersion := account.GetCredentialAsInt64("_token_version") + 1; tokenVersion < previousVersion {
		tokenVersion = previousVersion
	}
	credentials["_token_version"] = tokenVersion
	metadata, err := normalizeOAuthExtraPatch(account, extra)
	if err != nil {
		return err
	}
	strictCache, ok := cache.(StrictTokenCacheInvalidator)
	if !ok {
		return errOAuthCache
	}
	invalidate := func() error {
		if err := strictCache.InvalidateTokenStrict(ctx, account); err != nil {
			return errOAuthCache
		}
		return nil
	}
	writer, ok := s.accountRepo.(oauthCredentialsWriter)
	if !ok {
		return infraerrors.InternalServer("OAUTH_SAVE_UNAVAILABLE", "credential storage unavailable")
	}
	if err := writer.SaveOAuthCredentials(ctx, account, credentials, metadata, invalidate); err != nil {
		switch {
		case errors.Is(err, errOAuthCache):
			return errOAuthCache
		case errors.Is(err, ErrOAuthCredentialsChanged):
			return ErrOAuthCredentialsChanged
		default:
			return infraerrors.InternalServer("OAUTH_SAVE_FAILED", "could not save credentials and clear account error")
		}
	}
	if s.runtimeBlocker != nil {
		AfterAccountCommit(ctx, func(context.Context) {
			s.runtimeBlocker.ClearAccountSchedulingBlock(account.ID)
		})
	}
	return nil
}

func normalizeOAuthExtraPatch(account *Account, extra map[string]any) (map[string]any, error) {
	metadata := make(map[string]any)
	for key, value := range extra {
		if key == "plan_type" {
			copy := *account
			copy.Extra = map[string]any{"plan_type": value}
			if err := normalizePlanOverride(&copy); err != nil {
				return nil, err
			}
			if account.IsOpenAIUserOAuth() {
				metadata[key] = copy.Extra[key] // nil clears an existing override.
			}
			continue
		}
		if !account.allowsOAuthIdentityField(key) {
			continue
		}
		if text, ok := value.(string); ok && strings.TrimSpace(text) != "" {
			metadata[key] = strings.TrimSpace(text)
		}
	}
	return metadata, nil
}
