package admin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
)

// retryableBatchFailure preserves the per-item response contract without
// persisting a failed batch as an idempotent success.
type retryableBatchFailure struct{ data any }

func (*retryableBatchFailure) Error() string { return "batch write failed" }

type idempotencyStoreUnavailableMode int

const (
	idempotencyStoreUnavailableFailClose idempotencyStoreUnavailableMode = iota
	idempotencyStoreUnavailableFailOpen
)

func executeAdminIdempotent(
	c *gin.Context,
	scope string,
	payload any,
	ttl time.Duration,
	execute func(context.Context) (any, error),
) (*service.IdempotencyExecuteResult, error) {
	return executeAdminIdempotentWithTimeout(c, scope, payload, ttl, 0, execute)
}

func executeAdminIdempotentWithTimeout(
	c *gin.Context,
	scope string,
	payload any,
	ttl time.Duration,
	executionTimeout time.Duration,
	execute func(context.Context) (any, error),
) (*service.IdempotencyExecuteResult, error) {
	coordinator := service.DefaultIdempotencyCoordinator()
	if coordinator == nil {
		ctx := c.Request.Context()
		if executionTimeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), executionTimeout)
			defer cancel()
		}
		data, err := execute(ctx)
		if err != nil {
			return nil, err
		}
		return &service.IdempotencyExecuteResult{Data: data}, nil
	}

	actorScope := adminActorScope(c)

	return coordinator.Execute(c.Request.Context(), service.IdempotencyExecuteOptions{
		Scope:            scope,
		ActorScope:       actorScope,
		Method:           c.Request.Method,
		Route:            c.FullPath(),
		IdempotencyKey:   c.GetHeader("Idempotency-Key"),
		Payload:          payload,
		RequireKey:       true,
		TTL:              ttl,
		ExecutionTimeout: executionTimeout,
	}, execute)
}

// adminActorScope returns the idempotency actor scope for the authenticated admin.
// For scoped admin API keys, the scope includes both key ID and SHA-256 of the policy
// so cross-key or post-policy-change replays cannot hit another key's cached response.
// It falls back to "admin:0" when no auth subject is set on the request.
func adminActorScope(c *gin.Context) string {
	if c == nil {
		return "admin:0"
	}
	if c.Request != nil {
		if principal := adminaccess.FromContext(c.Request.Context()); principal != nil {
			policy, _ := json.Marshal(principal.Policy)
			digest := sha256.Sum256(policy)
			return "admin-key:" + principal.KeyID + ":" + hex.EncodeToString(digest[:])
		}
	}
	if subject, ok := middleware2.GetAuthSubjectFromContext(c); ok {
		return "admin:" + strconv.FormatInt(subject.UserID, 10)
	}
	return "admin:0"
}

func executeAdminIdempotentJSON(
	c *gin.Context,
	scope string,
	payload any,
	ttl time.Duration,
	execute func(context.Context) (any, error),
) {
	executeAdminIdempotentJSONWithMode(c, scope, payload, ttl, 0, idempotencyStoreUnavailableFailClose, execute)
}

func executeAdminIdempotentJSONWithTimeout(
	c *gin.Context,
	scope string,
	payload any,
	ttl time.Duration,
	executionTimeout time.Duration,
	execute func(context.Context) (any, error),
) {
	executeAdminIdempotentJSONWithMode(c, scope, payload, ttl, executionTimeout, idempotencyStoreUnavailableFailClose, execute)
}

func executeAdminIdempotentJSONFailOpenOnStoreUnavailable(
	c *gin.Context,
	scope string,
	payload any,
	ttl time.Duration,
	execute func(context.Context) (any, error),
) {
	executeAdminIdempotentJSONWithMode(c, scope, payload, ttl, 0, idempotencyStoreUnavailableFailOpen, execute)
}

func executeAdminIdempotentJSONWithMode(
	c *gin.Context,
	scope string,
	payload any,
	ttl time.Duration,
	executionTimeout time.Duration,
	mode idempotencyStoreUnavailableMode,
	execute func(context.Context) (any, error),
) {
	executeAdminIdempotentJSONWithProjection(c, scope, payload, ttl, executionTimeout, mode, execute, nil)
}

// executeAdminIdempotentJSONWithResponse 在实际执行及缓存重放之后统一约束响应。
func executeAdminIdempotentJSONWithResponse(
	c *gin.Context,
	scope string,
	payload any,
	ttl time.Duration,
	execute func(context.Context) (any, error),
	present func(any) any,
) {
	executeAdminIdempotentJSONWithProjection(c, scope, payload, ttl, 0, idempotencyStoreUnavailableFailClose, execute, present)
}

func executeAdminIdempotentJSONWithProjection(
	c *gin.Context,
	scope string,
	payload any,
	ttl time.Duration,
	executionTimeout time.Duration,
	mode idempotencyStoreUnavailableMode,
	execute func(context.Context) (any, error),
	present func(any) any,
) {
	if present == nil {
		present = func(data any) any { return data }
	}
	result, err := executeAdminIdempotentWithTimeout(c, scope, payload, ttl, executionTimeout, execute)
	if failed, ok := err.(*retryableBatchFailure); ok {
		// Batch clients read per-item results on HTTP 200. Signal failure in
		// the envelope instead of returning code=0 and message=success.
		c.JSON(http.StatusOK, response.Response{
			Code: http.StatusUnprocessableEntity, Reason: "BATCH_WRITE_FAILED",
			Message: failed.Error(), Data: present(failed.data),
		})
		return
	}
	if err != nil {
		if infraerrors.Code(err) == infraerrors.Code(service.ErrIdempotencyStoreUnavail) {
			strategy := "fail_close"
			if mode == idempotencyStoreUnavailableFailOpen {
				strategy = "fail_open"
			}
			service.RecordIdempotencyStoreUnavailable(c.FullPath(), scope, "handler_"+strategy)
			logger.LegacyPrintf("handler.idempotency", "[Idempotency] store unavailable: method=%s route=%s scope=%s strategy=%s", c.Request.Method, c.FullPath(), scope, strategy)
			if mode == idempotencyStoreUnavailableFailOpen {
				data, fallbackErr := execute(c.Request.Context())
				if fallbackErr != nil {
					response.ErrorFrom(c, fallbackErr)
					return
				}
				c.Header("X-Idempotency-Degraded", "store-unavailable")
				response.Success(c, present(data))
				return
			}
		}
		if retryAfter := service.RetryAfterSecondsFromError(err); retryAfter > 0 {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
		}
		response.ErrorFrom(c, err)
		return
	}
	if result != nil && result.Replayed {
		c.Header("X-Idempotency-Replayed", "true")
	}
	response.Success(c, present(result.Data))
}
