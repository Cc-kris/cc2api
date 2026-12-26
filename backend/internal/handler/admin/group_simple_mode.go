package admin

import (
	"net/http"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *GroupHandler) isSimpleMode() bool {
	return h.cfg != nil && h.cfg.RunMode == config.RunModeSimple
}

func (h *GroupHandler) rejectSimpleModeAdvancedOperation(c *gin.Context) bool {
	if !h.isSimpleMode() {
		return false
	}
	response.Error(c, http.StatusForbidden, "This group operation is not available in simple mode")
	return true
}

type simpleModeGroupResponse struct {
	ID                      int64     `json:"id"`
	Name                    string    `json:"name"`
	Description             string    `json:"description"`
	Platform                string    `json:"platform"`
	Status                  string    `json:"status"`
	SortOrder               int       `json:"sort_order"`
	CreatedAt               time.Time `json:"created_at"`
	UpdatedAt               time.Time `json:"updated_at"`
	AccountCount            int64     `json:"account_count,omitempty"`
	ActiveAccountCount      int64     `json:"active_account_count,omitempty"`
	RateLimitedAccountCount int64     `json:"rate_limited_account_count,omitempty"`
}

func groupForSimpleMode(g *service.Group) simpleModeGroupResponse {
	return simpleModeGroupResponse{
		ID: g.ID, Name: g.Name, Description: g.Description, Platform: g.Platform,
		Status: g.Status, SortOrder: g.SortOrder, CreatedAt: g.CreatedAt, UpdatedAt: g.UpdatedAt,
		AccountCount: g.AccountCount, ActiveAccountCount: g.ActiveAccountCount,
		RateLimitedAccountCount: g.RateLimitedAccountCount,
	}
}

func (h *GroupHandler) groupResponse(g *service.Group) any {
	if h.isSimpleMode() && g != nil {
		return groupForSimpleMode(g)
	}
	return dto.GroupFromServiceAdmin(g)
}

func (h *GroupHandler) groupListResponse(groups []service.Group) any {
	if h.isSimpleMode() {
		out := make([]simpleModeGroupResponse, 0, len(groups))
		for i := range groups {
			if groups[i].Platform != service.PlatformComposite {
				out = append(out, groupForSimpleMode(&groups[i]))
			}
		}
		return out
	}
	out := make([]dto.AdminGroup, 0, len(groups))
	for i := range groups {
		out = append(out, *dto.GroupFromServiceAdmin(&groups[i]))
	}
	return out
}

func isSubscriptionGroupCandidate(g *service.Group) bool {
	return g.Status == service.StatusActive && g.IsSubscriptionType() && g.Platform != service.PlatformComposite
}

// Bind only the allowed fields, so malformed advanced values are ignored too.
type simpleModeCreateGroupRequest struct {
	Name        string `json:"name" binding:"required"`
	Description string `json:"description"`
	Platform    string `json:"platform" binding:"omitempty,group_platform"`
}

func sanitizeCreateGroupRequestForSimpleMode(req simpleModeCreateGroupRequest) CreateGroupRequest {
	return CreateGroupRequest{
		Name: req.Name, Description: req.Description, Platform: req.Platform,
		RateMultiplier: 1, SubscriptionType: service.SubscriptionTypeStandard,
	}
}

type simpleModeUpdateGroupRequest struct {
	Name        string  `json:"name"`
	Description *string `json:"description"`
	Status      string  `json:"status" binding:"omitempty,oneof=active inactive"`
}
