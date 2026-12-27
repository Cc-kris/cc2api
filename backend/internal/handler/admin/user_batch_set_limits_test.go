package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type batchSetLimitsAdminServiceStub struct {
	*stubAdminService
	calls    []batchSetLimitsCall
	affected int
	err      error
}

type batchSetLimitsCall struct {
	userIDs     []int64
	concurrency *int
	rpmLimit    *int
}

func cloneLimitIntPtr(v *int) *int {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}

func (s *batchSetLimitsAdminServiceStub) BatchUpdateLimits(_ context.Context, userIDs []int64, concurrency, rpmLimit *int) (int, error) {
	s.calls = append(s.calls, batchSetLimitsCall{
		userIDs:     append([]int64(nil), userIDs...),
		concurrency: cloneLimitIntPtr(concurrency),
		rpmLimit:    cloneLimitIntPtr(rpmLimit),
	})
	if s.err != nil {
		return 0, s.err
	}
	if s.affected > 0 {
		return s.affected, nil
	}
	return len(userIDs), nil
}

func setupBatchSetLimitsRouter(svc service.AdminService) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler := NewUserHandler(svc, nil, nil, nil, nil, nil, nil)
	router.POST("/api/v1/admin/users/batch", handler.BatchAction)
	return router
}

func postBatchUsersAction(t *testing.T, router *gin.Engine, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/users/batch", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	return rec
}

func batchLimitIntPtr(v int) *int { return &v }

// AC20: 5 users with concurrency=3, rpm_limit=0 (unlimited), plus single-field & max 1000 boundary.
func TestBatchSetLimits_HandlerAcceptsValidPayloadsAndMax1000(t *testing.T) {
	ids1000 := make([]int64, 1000)
	for i := range ids1000 {
		ids1000[i] = int64(i + 1)
	}
	body1000, err := json.Marshal(map[string]any{
		"user_ids":    ids1000,
		"action":      "set_limits",
		"concurrency": 3,
		"rpm_limit":   0,
	})
	require.NoError(t, err)

	tests := []struct {
		name            string
		body            []byte
		wantUserIDs     []int64
		wantConcurrency *int
		wantRPMLimit    *int
		wantSuccess     int
	}{
		{
			name:            "five users concurrency 3 rpm 0",
			body:            []byte(`{"user_ids":[1,2,3,4,5],"action":"set_limits","concurrency":3,"rpm_limit":0}`),
			wantUserIDs:     []int64{1, 2, 3, 4, 5},
			wantConcurrency: batchLimitIntPtr(3),
			wantRPMLimit:    batchLimitIntPtr(0),
			wantSuccess:     5,
		},
		{
			name:            "concurrency only",
			body:            []byte(`{"user_ids":[10,20,10],"action":"set_limits","concurrency":6}`),
			wantUserIDs:     []int64{10, 20},
			wantConcurrency: batchLimitIntPtr(6),
			wantSuccess:     2,
		},
		{
			name:         "rpm_limit only",
			body:         []byte(`{"user_ids":[10,20],"action":"set_limits","rpm_limit":120}`),
			wantUserIDs:  []int64{10, 20},
			wantRPMLimit: batchLimitIntPtr(120),
			wantSuccess:  2,
		},
		{
			name:            "exact 1000 user ids allowed",
			body:            body1000,
			wantUserIDs:     ids1000,
			wantConcurrency: batchLimitIntPtr(3),
			wantRPMLimit:    batchLimitIntPtr(0),
			wantSuccess:     1000,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stub := &batchSetLimitsAdminServiceStub{stubAdminService: newStubAdminService()}
			rec := postBatchUsersAction(t, setupBatchSetLimitsRouter(stub), tc.body)

			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Len(t, stub.calls, 1)
			require.Equal(t, tc.wantUserIDs, stub.calls[0].userIDs)
			require.Equal(t, tc.wantConcurrency, stub.calls[0].concurrency)
			require.Equal(t, tc.wantRPMLimit, stub.calls[0].rpmLimit)

			var resp struct {
				Code int                     `json:"code"`
				Data BatchUserActionResponse `json:"data"`
			}
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
			require.Equal(t, 0, resp.Code)
			require.Equal(t, BatchUserActionResponse{
				Total:   tc.wantSuccess,
				Success: tc.wantSuccess,
				Failed:  0,
			}, resp.Data)
		})
	}
}

// AC21: negative concurrency/rpm_limit, missing both fields, and >1000 user_ids return 400.
func TestBatchSetLimits_HandlerRejectsInvalidRequests(t *testing.T) {
	tooManyIDs := make([]int64, 1001)
	for i := range tooManyIDs {
		tooManyIDs[i] = int64(i + 1)
	}
	tooManyBody, err := json.Marshal(map[string]any{
		"user_ids":    tooManyIDs,
		"action":      "set_limits",
		"concurrency": 3,
	})
	require.NoError(t, err)

	tests := []struct {
		name string
		body []byte
	}{
		{name: "negative concurrency", body: []byte(`{"user_ids":[1],"action":"set_limits","concurrency":-1}`)},
		{name: "negative rpm_limit", body: []byte(`{"user_ids":[1],"action":"set_limits","rpm_limit":-5}`)},
		{name: "missing both limits", body: []byte(`{"user_ids":[1],"action":"set_limits"}`)},
		{name: "more than 1000 user ids", body: tooManyBody},
		{name: "empty user ids", body: []byte(`{"user_ids":[],"action":"set_limits","concurrency":3}`)},
		{name: "unsupported action", body: []byte(`{"user_ids":[1],"action":"unknown","concurrency":3}`)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stub := &batchSetLimitsAdminServiceStub{stubAdminService: newStubAdminService()}
			rec := postBatchUsersAction(t, setupBatchSetLimitsRouter(stub), tc.body)

			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			require.Empty(t, stub.calls)
		})
	}
}

// AC61: Existing delete, disable, and add_tags actions remain completely unchanged.
func TestBatchUser_ExistingActionsUnchanged(t *testing.T) {
	router, adminSvc := setupAdminRouter()
	adminSvc.users = []service.User{
		{ID: 1, Email: "u1@example.com", Status: service.StatusActive, Tags: []service.UserTag{{ID: 7, Name: "vip"}}},
		{ID: 2, Email: "u2@example.com", Status: service.StatusActive},
	}

	// delete
	rec := postBatchUsersAction(t, router, []byte(`{"user_ids":[1,2],"action":"delete"}`))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, []int64{1, 2}, adminSvc.deletedUserIDs)
	var delResp struct {
		Data BatchUserActionResponse `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &delResp))
	require.Equal(t, BatchUserActionResponse{Total: 2, Success: 2}, delResp.Data)

	// disable
	rec = postBatchUsersAction(t, router, []byte(`{"user_ids":[1],"action":"disable"}`))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, []int64{1}, adminSvc.updatedUserIDs)
	require.Equal(t, service.StatusDisabled, adminSvc.updatedUsers[0].Status)

	// add_tags
	rec = postBatchUsersAction(t, router, []byte(`{"user_ids":[1,2],"action":"add_tags","tag_ids":[9]}`))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, []int64{7, 9}, *adminSvc.updatedUsers[1].TagIDs)
	require.Equal(t, []int64{9}, *adminSvc.updatedUsers[2].TagIDs)
}
