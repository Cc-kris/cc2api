//go:build unit

package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type batchDeleteAdminService struct {
	service.AdminService
	called int
	ids    []int64
	err    error
}

func (s *batchDeleteAdminService) BatchDeleteAccounts(_ context.Context, ids []int64) (*service.AccountBatchDeleteResult, error) {
	s.called++
	s.ids = ids
	return &service.AccountBatchDeleteResult{SucceededIDs: []int64{1}, FailedIDs: []int64{2}, FailedReasons: map[int64]string{2: "retry"}}, s.err
}
func TestAccountBatchDeleteHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name, body  string
		err         error
		code, calls int
	}{
		{name: "receipt", body: `{"account_ids":[1,2]}`, code: 200, calls: 1},
		{name: "empty", body: `{"account_ids":[]}`, code: 400},
		{name: "missing", body: `{}`, code: 400},
		{name: "fraction", body: `{"account_ids":[1.5]}`, code: 400},
		{name: "invalid JSON", body: `{`, code: 400},
		{name: "forbidden", body: `{"account_ids":[1]}`, err: infraerrors.Forbidden("FORBIDDEN", "forbidden"), code: 403, calls: 1},
		{name: "not found", body: `{"account_ids":[1]}`, err: service.ErrAccountNotFound, code: 404, calls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &batchDeleteAdminService{err: tc.err}
			router := gin.New()
			router.POST("/accounts/batch-delete", (&AccountHandler{adminService: svc}).BatchDelete)
			req := httptest.NewRequest(http.MethodPost, "/accounts/batch-delete", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			require.Equal(t, tc.code, rec.Code)
			require.Equal(t, tc.calls, svc.called)
			if tc.code == 200 {
				var result struct {
					Data service.AccountBatchDeleteResult `json:"data"`
				}
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &result))
				require.Equal(t, []int64{1, 2}, svc.ids)
				require.Equal(t, []int64{1}, result.Data.SucceededIDs)
				require.Equal(t, []int64{2}, result.Data.FailedIDs)
				require.Equal(t, "retry", result.Data.FailedReasons[2])
			}
		})
	}
}
