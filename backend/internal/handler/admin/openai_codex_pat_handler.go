package admin

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
)

// OpenAICodexPATCreateRequest is the body of POST /admin/openai/create-from-codex-pat.
type OpenAICodexPATCreateRequest struct {
	AccessToken             string         `json:"access_token" binding:"required"`
	Name                    string         `json:"name"`
	Notes                   *string        `json:"notes"`
	GroupIDs                []int64        `json:"group_ids"`
	ProxyID                 *int64         `json:"proxy_id"`
	Concurrency             *int           `json:"concurrency"`
	Priority                *int           `json:"priority"`
	RateMultiplier          *float64       `json:"rate_multiplier"`
	LoadFactor              *int           `json:"load_factor"`
	ExpiresAt               *int64         `json:"expires_at"`
	AutoPauseOnExpired      *bool          `json:"auto_pause_on_expired"`
	CredentialExtras        map[string]any `json:"credential_extras"`
	Extra                   map[string]any `json:"extra"`
	SkipDefaultGroupBind    *bool          `json:"skip_default_group_bind"`
	ConfirmMixedChannelRisk *bool          `json:"confirm_mixed_channel_risk"`
}

// CreateAccountFromCodexPAT creates an OpenAI OAuth-typed account from a Codex at-* personal access token.
// POST /api/v1/admin/openai/create-from-codex-pat
func (h *OpenAIOAuthHandler) CreateAccountFromCodexPAT(c *gin.Context) {
	var req OpenAICodexPATCreateRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	if req.Concurrency != nil && *req.Concurrency < 0 {
		response.BadRequest(c, "concurrency must be >= 0")
		return
	}
	if req.Priority != nil && *req.Priority < 0 {
		response.BadRequest(c, "priority must be >= 0")
		return
	}
	if req.RateMultiplier != nil && *req.RateMultiplier < 0 {
		response.BadRequest(c, "rate_multiplier must be >= 0")
		return
	}
	if req.LoadFactor != nil && *req.LoadFactor > 10000 {
		response.BadRequest(c, "load_factor must be <= 10000")
		return
	}

	proxyURL, err := h.codexPATProxyURL(c, req.ProxyID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	accessToken := strings.TrimSpace(req.AccessToken)
	whoami, err := h.openaiOAuthService.ValidateCodexPersonalAccessToken(c.Request.Context(), accessToken, proxyURL)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	// Server-owned credential fields (token, identity, PAT markers) are applied
	// after the caller's extras, so a request cannot override them.
	credentials := mergeCodexImportMap(
		sanitizeCodexImportCredentialExtras(req.CredentialExtras),
		h.openaiOAuthService.BuildCodexPATAccountCredentials(accessToken, whoami),
	)

	extra := mergeCodexImportMap(req.Extra, map[string]any{
		"import_source":       "codex_personal_access_token",
		"auth_provider":       "codex_personal_access_token",
		"imported_at":         time.Now().UTC().Format(time.RFC3339),
		"access_token_sha256": codexTokenFingerprint(accessToken),
	})

	concurrency := 3
	if req.Concurrency != nil {
		concurrency = *req.Concurrency
	}
	priority := 50
	if req.Priority != nil {
		priority = *req.Priority
	}
	skipDefaultGroupBind := false
	if req.SkipDefaultGroupBind != nil {
		skipDefaultGroupBind = *req.SkipDefaultGroupBind
	}

	account, err := h.adminService.CreateAccount(c.Request.Context(), &service.CreateAccountInput{
		Name:                  buildOpenAICodexPATAccountName(req.Name, whoami),
		Notes:                 req.Notes,
		Platform:              service.PlatformOpenAI,
		Type:                  service.AccountTypeOAuth,
		Credentials:           credentials,
		Extra:                 extra,
		ProxyID:               req.ProxyID,
		Concurrency:           concurrency,
		Priority:              priority,
		RateMultiplier:        req.RateMultiplier,
		LoadFactor:            req.LoadFactor,
		GroupIDs:              req.GroupIDs,
		ExpiresAt:             req.ExpiresAt,
		AutoPauseOnExpired:    req.AutoPauseOnExpired,
		SkipDefaultGroupBind:  skipDefaultGroupBind,
		SkipMixedChannelCheck: req.ConfirmMixedChannelRisk != nil && *req.ConfirmMixedChannelRisk,
	})
	if err != nil {
		writeCodexPATCreateError(c, err)
		return
	}

	response.Success(c, dto.AccountFromService(account))
}

// revalidateCodexPAT re-checks a stored PAT through the PAT identity endpoint
// using the account's proxy, and returns the refreshed credentials.
func (h *OpenAIOAuthHandler) revalidateCodexPAT(c *gin.Context, account *service.Account) (map[string]any, error) {
	proxyURL, err := h.codexPATProxyURL(c, account.ProxyID)
	if err != nil {
		return nil, err
	}
	accessToken := strings.TrimSpace(account.GetCredential("access_token"))
	whoami, err := h.openaiOAuthService.ValidateCodexPersonalAccessToken(c.Request.Context(), accessToken, proxyURL)
	if err != nil {
		return nil, err
	}
	return h.openaiOAuthService.BuildCodexPATAccountCredentials(accessToken, whoami), nil
}

// writeCodexPATCreateError maps a mixed-channel conflict to HTTP 409 with the
// stable code in top-level error and reason. The group name, platforms, and
// credentials are not echoed. Other errors use the standard error response.
func writeCodexPATCreateError(c *gin.Context, err error) {
	var mixedErr *service.MixedChannelError
	if errors.As(err, &mixedErr) {
		c.JSON(http.StatusConflict, gin.H{
			"error":   "mixed_channel_warning",
			"reason":  "mixed_channel_warning",
			"message": "this account would mix channels in one group; confirm the mixed channel risk to continue",
		})
		return
	}
	response.ErrorFrom(c, err)
}

// codexPATProxyURL resolves the proxy for PAT validation. No proxy ID means a
// direct request. A proxy ID that cannot be resolved fails closed, so the
// validation never silently goes out on a direct connection.
func (h *OpenAIOAuthHandler) codexPATProxyURL(c *gin.Context, proxyID *int64) (string, error) {
	if proxyID == nil {
		return "", nil
	}
	proxy, err := h.adminService.GetProxy(c.Request.Context(), *proxyID)
	if err != nil {
		return "", err
	}
	if proxy == nil {
		return "", infraerrors.New(http.StatusBadRequest, "OPENAI_CODEX_PAT_PROXY_INVALID", "proxy not found for Codex personal access token validation")
	}
	return proxy.URL(), nil
}

func buildOpenAICodexPATAccountName(name string, whoami *service.CodexPATWhoami) string {
	name = strings.TrimSpace(name)
	if name != "" {
		return name
	}
	if whoami != nil {
		for _, candidate := range []string{whoami.Email, whoami.ChatGPTAccountID, whoami.ChatGPTUserID} {
			if candidate = strings.TrimSpace(candidate); candidate != "" {
				return candidate
			}
		}
	}
	return "Codex PAT Account"
}
