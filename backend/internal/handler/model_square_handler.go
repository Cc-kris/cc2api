package handler

import (
	"context"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type modelSquareService interface {
	ListGroups(ctx context.Context, userID int64, acceptLanguage string) (*service.ModelSquareGroupsResult, error)
	ListModels(ctx context.Context, userID, groupID int64, query service.ModelSquareModelsQuery) (*service.ModelSquareModelsResult, error)
}

type modelSquareSettings interface {
	GetModelSquareRuntime(ctx context.Context) service.ModelSquareRuntime
}

type ModelSquareHandler struct {
	service  modelSquareService
	settings modelSquareSettings
}

func NewModelSquareHandler(modelSquareService *service.ModelSquareService, settingService *service.SettingService) *ModelSquareHandler {
	return &ModelSquareHandler{service: modelSquareService, settings: settingService}
}

func (h *ModelSquareHandler) enabled(ctx context.Context) bool {
	if h.settings == nil {
		return false
	}
	return h.settings.GetModelSquareRuntime(ctx).Enabled
}

func (h *ModelSquareHandler) ListGroups(c *gin.Context) {
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.Unauthorized(c, "unauthorized")
		return
	}
	if !h.enabled(c.Request.Context()) {
		response.Forbidden(c, "model square is disabled")
		return
	}
	// The group names depend on Accept-Language, so caches must key on that header too.
	// Add (not Set) keeps the Vary: Origin value that the CORS middleware writes.
	c.Writer.Header().Add("Vary", "Accept-Language")
	result, err := h.service.ListGroups(c.Request.Context(), subject.UserID, c.GetHeader("Accept-Language"))
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	if result.Groups == nil {
		result.Groups = []service.ModelSquareGroupItem{}
	}
	response.Success(c, result)
}

func (h *ModelSquareHandler) ListModels(c *gin.Context) {
	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok || subject.UserID <= 0 {
		response.Unauthorized(c, "unauthorized")
		return
	}
	if !h.enabled(c.Request.Context()) {
		response.Forbidden(c, "model square is disabled")
		return
	}
	groupID, err := strconv.ParseInt(c.Param("group_id"), 10, 64)
	if err != nil || groupID <= 0 {
		response.BadRequest(c, "invalid group_id")
		return
	}
	pageSize := 50
	if raw := c.Query("page_size"); raw != "" {
		pageSize, err = strconv.Atoi(raw)
		if err != nil {
			response.BadRequest(c, "invalid page_size")
			return
		}
	}
	var catalogUpdatedAt *time.Time
	if raw := c.Query("catalog_updated_at"); raw != "" {
		value, parseErr := time.Parse(time.RFC3339Nano, raw)
		if parseErr != nil {
			response.BadRequest(c, "invalid catalog_updated_at")
			return
		}
		catalogUpdatedAt = &value
	}
	result, err := h.service.ListModels(c.Request.Context(), subject.UserID, groupID, service.ModelSquareModelsQuery{
		Search: c.Query("q"), Cursor: c.Query("cursor"), PageSize: pageSize,
		CatalogUpdatedAt: catalogUpdatedAt,
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	if result.Items == nil {
		result.Items = []service.ModelSquareModelItem{}
	}
	response.Success(c, result)
}
