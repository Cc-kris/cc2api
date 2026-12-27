//go:build unit

package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type restoreHandlerSubRepoStub struct {
	service.UserSubscriptionRepository
	sub          *service.UserSubscription
	existsActive bool
}

func (r *restoreHandlerSubRepoStub) GetByID(_ context.Context, id int64) (*service.UserSubscription, error) {
	if r.sub == nil || r.sub.ID != id || r.sub.DeletedAt != nil {
		return nil, service.ErrSubscriptionNotFound
	}
	cp := *r.sub
	return &cp, nil
}

func (r *restoreHandlerSubRepoStub) GetByIDIncludeDeleted(_ context.Context, id int64) (*service.UserSubscription, error) {
	if r.sub == nil || r.sub.ID != id {
		return nil, service.ErrSubscriptionNotFound
	}
	cp := *r.sub
	return &cp, nil
}

func (r *restoreHandlerSubRepoStub) ExistsActiveByUserIDAndGroupID(context.Context, int64, int64) (bool, error) {
	return r.existsActive, nil
}

func (r *restoreHandlerSubRepoStub) Delete(_ context.Context, id int64) error {
	if r.sub == nil || r.sub.ID != id {
		return service.ErrSubscriptionNotFound
	}
	now := time.Now()
	r.sub.DeletedAt = &now
	return nil
}

func (r *restoreHandlerSubRepoStub) Restore(_ context.Context, id int64, restoredStatus string) (*service.UserSubscription, error) {
	if r.sub == nil || r.sub.ID != id {
		return nil, service.ErrSubscriptionNotFound
	}
	r.sub.Status = restoredStatus
	r.sub.DeletedAt = nil
	cp := *r.sub
	return &cp, nil
}

func TestSubscriptionHandler_RevokeAndRestore(t *testing.T) {
	gin.SetMode(gin.TestMode)
	deletedAt := time.Now().Add(-time.Hour)
	repo := &restoreHandlerSubRepoStub{
		sub: &service.UserSubscription{
			ID:        42,
			UserID:    7,
			GroupID:   3,
			Status:    service.SubscriptionStatusActive,
			ExpiresAt: time.Now().Add(24 * time.Hour),
			DeletedAt: &deletedAt,
		},
	}
	svc := service.NewSubscriptionService(nil, repo, nil, nil, nil)
	t.Cleanup(svc.Stop)
	h := NewSubscriptionHandler(svc)

	// Restore succeeds and returns active subscription with no revoked_at.
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Params = gin.Params{{Key: "id", Value: "42"}}
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/subscriptions/42/restore", nil)
	h.Restore(c)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var restoredResp struct {
		Data struct {
			ID        int64      `json:"id"`
			Status    string     `json:"status"`
			RevokedAt *time.Time `json:"revoked_at"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &restoredResp))
	require.Equal(t, int64(42), restoredResp.Data.ID)
	require.Equal(t, service.SubscriptionStatusActive, restoredResp.Data.Status)
	require.Nil(t, restoredResp.Data.RevokedAt)

	// Second restore returns 409 SUBSCRIPTION_NOT_REVOKED.
	w2 := httptest.NewRecorder()
	c2, _ := gin.CreateTestContext(w2)
	c2.Params = gin.Params{{Key: "id", Value: "42"}}
	c2.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/subscriptions/42/restore", nil)
	h.Restore(c2)
	require.Equal(t, http.StatusConflict, w2.Code)
	require.Contains(t, w2.Body.String(), "SUBSCRIPTION_NOT_REVOKED")

	// Revoke via POST /subscriptions/:id/revoke works.
	w3 := httptest.NewRecorder()
	c3, _ := gin.CreateTestContext(w3)
	c3.Params = gin.Params{{Key: "id", Value: "42"}}
	c3.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/subscriptions/42/revoke", nil)
	h.Revoke(c3)
	require.Equal(t, http.StatusOK, w3.Code)
	require.NotNil(t, repo.sub.DeletedAt)

	// Restore with conflicting live subscription returns 409 SUBSCRIPTION_RESTORE_CONFLICT.
	repo.existsActive = true
	w4 := httptest.NewRecorder()
	c4, _ := gin.CreateTestContext(w4)
	c4.Params = gin.Params{{Key: "id", Value: "42"}}
	c4.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/subscriptions/42/restore", nil)
	h.Restore(c4)
	require.Equal(t, http.StatusConflict, w4.Code)
	require.Contains(t, w4.Body.String(), "SUBSCRIPTION_RESTORE_CONFLICT")
}
