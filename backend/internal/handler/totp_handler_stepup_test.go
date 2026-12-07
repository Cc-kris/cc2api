package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
	"github.com/pquerna/otp/totp"
	"github.com/stretchr/testify/require"
)

type totpHandlerUserRepoStub struct {
	service.UserRepository
	user *service.User
}

func (s *totpHandlerUserRepoStub) GetByID(_ context.Context, _ int64) (*service.User, error) {
	return s.user, nil
}

type totpHandlerCacheStub struct {
	service.TotpCache
	grants map[string]time.Duration
}

func (s *totpHandlerCacheStub) GetVerifyAttempts(_ context.Context, _ int64) (int, error) {
	return 0, nil
}
func (s *totpHandlerCacheStub) IncrementVerifyAttempts(_ context.Context, _ int64) (int, error) {
	return 1, nil
}
func (s *totpHandlerCacheStub) ClearVerifyAttempts(_ context.Context, _ int64) error { return nil }
func (s *totpHandlerCacheStub) SetStepUpGrant(_ context.Context, _ int64, sessionKey string, ttl time.Duration) error {
	if s.grants == nil {
		s.grants = map[string]time.Duration{}
	}
	s.grants[sessionKey] = ttl
	return nil
}
func (s *totpHandlerCacheStub) HasStepUpGrant(_ context.Context, _ int64, sessionKey string) (bool, error) {
	_, ok := s.grants[sessionKey]
	return ok, nil
}

type totpHandlerEncryptorStub struct{}

func (totpHandlerEncryptorStub) Encrypt(p string) (string, error) { return p, nil }
func (totpHandlerEncryptorStub) Decrypt(c string) (string, error) { return c, nil }

func TestTotpHandlerStepUp(t *testing.T) {
	gin.SetMode(gin.TestMode)

	key, err := totp.Generate(totp.GenerateOpts{Issuer: "Sub2API", AccountName: "admin@example.com"})
	require.NoError(t, err)
	secret := key.Secret()
	validCode, err := totp.GenerateCode(secret, time.Now())
	require.NoError(t, err)

	user := &service.User{
		ID:                  9,
		Email:               "admin@example.com",
		Role:                service.RoleAdmin,
		TotpEnabled:         true,
		TotpSecretEncrypted: &secret,
	}
	cache := &totpHandlerCacheStub{}
	svc := service.NewTotpService(&totpHandlerUserRepoStub{user: user}, totpHandlerEncryptorStub{}, cache, nil, nil, nil)
	h := NewTotpHandler(svc)

	t.Run("unauthenticated returns 401", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/user/totp/step-up", bytes.NewBufferString(`{"code":"123456"}`))
		c.Request.Header.Set("Content-Type", "application/json")

		h.StepUp(c)
		require.Equal(t, http.StatusUnauthorized, rec.Code)
	})

	t.Run("missing code returns 400", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/user/totp/step-up", bytes.NewBufferString(`{}`))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: user.ID})

		h.StepUp(c)
		require.Equal(t, http.StatusBadRequest, rec.Code)
	})

	t.Run("valid code stores grant keyed by sid", func(t *testing.T) {
		body, _ := json.Marshal(map[string]string{"code": validCode})
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/user/totp/step-up", bytes.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: user.ID})
		c.Set(middleware2.ContextKeySessionID, "sid-99")

		h.StepUp(c)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Contains(t, rec.Body.String(), `"verified":true`)
		require.Contains(t, rec.Body.String(), `"expires_in":900`)
		require.Equal(t, service.StepUpGrantTTL, cache.grants["sid-99"])
	})
}
