package admin

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
)

// Duplicate creates an inactive, unschedulable copy of an account.
// POST /api/v1/admin/accounts/:id/duplicate
// Requires the Idempotency-Key header. Retrying with the same key returns the
// copy that was already committed.
func (h *AccountHandler) Duplicate(c *gin.Context) {
	accountID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || accountID <= 0 {
		response.BadRequest(c, "Invalid account ID")
		return
	}
	operationKey := strings.TrimSpace(c.GetHeader("Idempotency-Key"))
	if operationKey == "" {
		response.BadRequest(c, "Idempotency-Key header is required")
		return
	}
	actorScope := adminActorScope(c)
	var operatorID *int64
	if subject, ok := middleware2.GetAuthSubjectFromContext(c); ok && subject.UserID > 0 {
		operatorID = &subject.UserID
	}

	// 幂等协调器命中已成功 key 时直接回放缓存体，不会再进 service。
	// 源或副本被删除后，旧 key 必须立刻得到 409 而不是不存在的旧副本。
	if committed, recoverErr := h.adminService.RecoverDuplicateAccount(c.Request.Context(), accountID, actorScope, operationKey); recoverErr != nil {
		if infraerrors.Code(recoverErr) == http.StatusConflict {
			response.ErrorFrom(c, recoverErr)
			return
		}
		// 非冲突错误（例如仓储瞬时失败）不阻断后续幂等协调器，但必须留痕，
		// 否则「查不到已提交副本」会被静默当成「从未提交」。
		logger.LegacyPrintf("handler.account", "[AccountDuplicate] pre-check recovery failed: account_id=%d actor_scope=%s error=%v", accountID, actorScope, recoverErr)
	} else if committed != nil {
		c.Header("X-Idempotency-Replayed", "true")
		response.Success(c, dto.AccountFromService(committed))
		return
	}

	result, err := executeAdminIdempotent(
		c,
		"admin.accounts.duplicate",
		struct {
			AccountID int64 `json:"account_id"`
		}{AccountID: accountID},
		service.DefaultWriteIdempotencyTTL(),
		func(ctx context.Context) (any, error) {
			account, execErr := h.adminService.DuplicateAccount(ctx, accountID, actorScope, operationKey, operatorID)
			if execErr != nil {
				return nil, execErr
			}
			return dto.AccountFromService(account), nil
		},
	)
	if err != nil {
		reason := infraerrors.Reason(err)
		if reason == infraerrors.Reason(service.ErrIdempotencyInProgress) || reason == infraerrors.Reason(service.ErrIdempotencyStoreUnavail) {
			recovered, recoverErr := h.adminService.RecoverDuplicateAccount(c.Request.Context(), accountID, actorScope, operationKey)
			if recoverErr != nil {
				logger.LegacyPrintf("handler.account", "[AccountDuplicate] recovery failed: account_id=%d actor_scope=%s reason=%s error=%v", accountID, actorScope, reason, recoverErr)
			} else if recovered != nil {
				c.Header("X-Idempotency-Recovered", "true")
				response.Success(c, dto.AccountFromService(recovered))
				return
			}
		}
		response.ErrorFrom(c, err)
		return
	}

	if result != nil && result.Replayed {
		c.Header("X-Idempotency-Replayed", "true")
	}
	response.Success(c, result.Data)
}
