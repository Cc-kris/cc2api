package admin

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type opsRealtimeCancelAccountRepo struct {
	service.AccountRepository
	err error
}

func (r *opsRealtimeCancelAccountRepo) ListOpsAccountsForStats(_ context.Context, _ string, _ *int64) ([]service.Account, error) {
	return nil, r.err
}

func (r *opsRealtimeCancelAccountRepo) ListWithFilters(_ context.Context, _ pagination.PaginationParams, _, _, _, _ string, _ int64, _ string) ([]service.Account, *pagination.PaginationResult, error) {
	return nil, nil, r.err
}

func TestIsOpsRealtimeRequestCanceled(t *testing.T) {
	gin.SetMode(gin.TestMode)

	require.False(t, isOpsRealtimeRequestCanceled(nil, nil))
	require.False(t, isOpsRealtimeRequestCanceled(nil, errors.New("db timeout")))
	require.True(t, isOpsRealtimeRequestCanceled(nil, context.Canceled))
	require.True(t, isOpsRealtimeRequestCanceled(nil, errors.New("pq: canceling statement due to user request")))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)
	require.True(t, isOpsRealtimeRequestCanceled(c, errors.New("wrapped query failed")))
}

func TestOpsRealtimeHandlers_CanceledRequestDoesNotWrite5xx(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		name      string
		err       error
		cancelCtx bool
	}{
		{name: "context_canceled_err", err: context.Canceled},
		{name: "pg_user_cancel_err", err: errors.New("ERROR: canceling statement due to user request (SQLSTATE 57014)")},
		{name: "request_ctx_canceled", err: errors.New("query aborted"), cancelCtx: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			accountRepo := &opsRealtimeCancelAccountRepo{err: tc.err}
			opSvc := service.NewOpsService(nil, nil, nil, accountRepo, nil, nil, nil, nil, nil, nil, nil)
			h := NewOpsHandler(opSvc)

			for _, endpoint := range []struct {
				path string
				fn   gin.HandlerFunc
			}{
				{path: "/ops/concurrency", fn: h.GetConcurrencyStats},
				{path: "/ops/account-availability", fn: h.GetAccountAvailability},
			} {
				w := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(w)
				reqCtx := context.Background()
				if tc.cancelCtx {
					var cancel context.CancelFunc
					reqCtx, cancel = context.WithCancel(reqCtx)
					cancel()
				}
				c.Request = httptest.NewRequest(http.MethodGet, endpoint.path, nil).WithContext(reqCtx)

				endpoint.fn(c)

				require.False(t, c.Writer.Written(), "%s should not write a secondary response on cancel", endpoint.path)
				require.Zero(t, w.Body.Len(), "%s body should stay empty on cancel", endpoint.path)
			}
		})
	}
}

func TestOpsRealtimeHandlers_NonCancelErrorWrites5xx(t *testing.T) {
	gin.SetMode(gin.TestMode)
	accountRepo := &opsRealtimeCancelAccountRepo{err: errors.New("unexpected db error")}
	opSvc := service.NewOpsService(nil, nil, nil, accountRepo, nil, nil, nil, nil, nil, nil, nil)
	h := NewOpsHandler(opSvc)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/ops/concurrency", nil)

	h.GetConcurrencyStats(c)

	require.Equal(t, http.StatusInternalServerError, w.Code)
}
