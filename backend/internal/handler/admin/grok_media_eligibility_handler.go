package admin

import (
	"strconv"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type grokMediaEligibilityResponse struct {
	AccountID int64  `json:"account_id"`
	Mode      string `json:"mode"`
	Eligible  bool   `json:"eligible"`
	Reason    string `json:"reason"`
}

func (h *AccountHandler) GetGrokMediaEligibility(c *gin.Context) {
	account, err := h.grokOAuthMediaAccount(c)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, buildGrokMediaEligibilityResponse(account))
}

func (h *AccountHandler) UpdateGrokMediaEligibility(c *gin.Context) {
	account, err := h.grokOAuthMediaAccount(c)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	var req struct {
		Mode string `json:"mode" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "mode is required")
		return
	}
	var override *bool
	switch req.Mode {
	case "auto":
	case "enabled", "disabled":
		enabled := req.Mode == "enabled"
		override = &enabled
	default:
		response.ErrorFrom(c, infraerrors.BadRequest("GROK_MEDIA_ELIGIBILITY_INVALID_MODE", "mode must be auto, enabled, or disabled"))
		return
	}
	updated, err := h.adminService.UpdateGrokMediaEligibility(c.Request.Context(), account.ID, override)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	if err := validateGrokOAuthMediaAccount(updated); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, buildGrokMediaEligibilityResponse(updated))
}

func (h *AccountHandler) grokOAuthMediaAccount(c *gin.Context) (*service.Account, error) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		return nil, infraerrors.BadRequest("INVALID_ACCOUNT_ID", "Invalid account ID")
	}
	account, err := h.adminService.GetAccount(c.Request.Context(), id)
	if err != nil {
		return nil, err
	}
	return account, validateGrokOAuthMediaAccount(account)
}

func validateGrokOAuthMediaAccount(account *service.Account) error {
	if account == nil {
		return service.ErrAccountNotFound
	}
	if !account.IsGrokOAuth() {
		return infraerrors.BadRequest("GROK_MEDIA_ELIGIBILITY_UNSUPPORTED_ACCOUNT", "media eligibility is only supported for Grok OAuth accounts")
	}
	return nil
}

func buildGrokMediaEligibilityResponse(account *service.Account) grokMediaEligibilityResponse {
	mode := "auto"
	if value, ok := account.Extra[service.GrokMediaEligibleExtraKey].(bool); ok {
		mode = "disabled"
		if value {
			mode = "enabled"
		}
	}
	eligible, reason := account.GrokMediaGenerationEligibility()
	return grokMediaEligibilityResponse{AccountID: account.ID, Mode: mode, Eligible: eligible, Reason: reason}
}
