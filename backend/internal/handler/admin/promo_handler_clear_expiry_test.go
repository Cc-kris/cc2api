//go:build unit

package admin

import (
	"bytes"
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

type promoHandlerRepoStub struct {
	service.PromoCodeRepository
	stored *service.PromoCode
}

func (r *promoHandlerRepoStub) GetByID(_ context.Context, id int64) (*service.PromoCode, error) {
	if r.stored == nil || r.stored.ID != id {
		return nil, service.ErrPromoCodeNotFound
	}
	cp := *r.stored
	return &cp, nil
}

func (r *promoHandlerRepoStub) Update(_ context.Context, code *service.PromoCode) error {
	cp := *code
	r.stored = &cp
	return nil
}

func TestPromoHandlerUpdate_ClearAndPreserveExpiry(t *testing.T) {
	gin.SetMode(gin.TestMode)
	orig := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	repo := &promoHandlerRepoStub{
		stored: &service.PromoCode{
			ID:        10,
			Code:      "CLEARME",
			Status:    service.PromoCodeStatusActive,
			ExpiresAt: &orig,
		},
	}
	h := NewPromoHandler(service.NewPromoService(repo, nil, nil, nil, nil))

	// 1. Omitted expires_at preserves existing timestamp.
	{
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Params = gin.Params{{Key: "id", Value: "10"}}
		c.Request = httptest.NewRequest(http.MethodPut, "/api/v1/admin/promo-codes/10", bytes.NewBufferString(`{"notes":"keep"}`))
		c.Request.Header.Set("Content-Type", "application/json")
		h.Update(c)
		require.Equal(t, http.StatusOK, w.Code)
		require.NotNil(t, repo.stored.ExpiresAt)
		require.True(t, orig.Equal(*repo.stored.ExpiresAt))
	}

	// 2. expires_at: 0 clears expiry to nil (DB NULL).
	{
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Params = gin.Params{{Key: "id", Value: "10"}}
		c.Request = httptest.NewRequest(http.MethodPut, "/api/v1/admin/promo-codes/10", bytes.NewBufferString(`{"expires_at":0}`))
		c.Request.Header.Set("Content-Type", "application/json")
		h.Update(c)
		require.Equal(t, http.StatusOK, w.Code)
		require.Nil(t, repo.stored.ExpiresAt)
		var resp struct {
			Data struct {
				ExpiresAt *time.Time `json:"expires_at"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		require.Nil(t, resp.Data.ExpiresAt)
	}
}
