//go:build unit

package handler

// T16 / V06-AC06 / V06-AC32: HTTP POST /api/v1/auth/register → quota rows.
//
// The audit AUDIT_V06_T16_QUOTA_REGISTRATION.md flagged the missing HTTP-layer
// evidence: existing tests only drove AuthService.Register directly. These tests
// go through the real Gin handler (JSON binding, turnstile gate, service call,
// token response) with a recording user-platform-quota repository, and assert
// the exact platform set handed to BulkInsertInitial. No DB, no network.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// registerQuotaUserRepoStub satisfies service.UserRepository for the register
// path. All unused methods are promoted from userHandlerRepoStub (unit build).
type registerQuotaUserRepoStub struct {
	*userHandlerRepoStub
	nextID  int64
	exists  bool
	created []*service.User
}

func newRegisterQuotaUserRepoStub(nextID int64) *registerQuotaUserRepoStub {
	return &registerQuotaUserRepoStub{
		userHandlerRepoStub: &userHandlerRepoStub{},
		nextID:              nextID,
	}
}

func (s *registerQuotaUserRepoStub) Create(_ context.Context, user *service.User) error {
	user.ID = s.nextID
	cloned := *user
	s.created = append(s.created, &cloned)
	return nil
}

func (s *registerQuotaUserRepoStub) CreateWithEmailAliasGuard(ctx context.Context, user *service.User) error {
	return s.Create(ctx, user)
}

func (s *registerQuotaUserRepoStub) GetByEmail(context.Context, string) (*service.User, error) {
	return nil, service.ErrUserNotFound
}

func (s *registerQuotaUserRepoStub) ExistsByEmail(context.Context, string) (bool, error) {
	return s.exists, nil
}

type registerQuotaRepoStub struct {
	bulkInsertCalls [][]service.UserPlatformQuotaRecord
	bulkInsertErr   error
}

func (s *registerQuotaRepoStub) BulkInsertInitial(_ context.Context, records []service.UserPlatformQuotaRecord) error {
	cloned := make([]service.UserPlatformQuotaRecord, len(records))
	copy(cloned, records)
	s.bulkInsertCalls = append(s.bulkInsertCalls, cloned)
	return s.bulkInsertErr
}

func (s *registerQuotaRepoStub) GetByUserPlatform(context.Context, int64, string) (*service.UserPlatformQuotaRecord, error) {
	panic("unexpected GetByUserPlatform call")
}

func (s *registerQuotaRepoStub) ListByUser(context.Context, int64) ([]service.UserPlatformQuotaRecord, error) {
	panic("unexpected ListByUser call")
}

func (s *registerQuotaRepoStub) IncrementUsageWithReset(context.Context, int64, string, float64, time.Time) error {
	panic("unexpected IncrementUsageWithReset call")
}

func (s *registerQuotaRepoStub) UpsertForUser(context.Context, int64, []service.UserPlatformQuotaRecord) error {
	panic("unexpected UpsertForUser call")
}

func (s *registerQuotaRepoStub) ResetExpiredWindow(context.Context, int64, string, string, time.Time) error {
	panic("unexpected ResetExpiredWindow call")
}

func newRegisterQuotaAuthHandler(
	t *testing.T,
	settings map[string]string,
	userRepo *registerQuotaUserRepoStub,
	quotaRepo *registerQuotaRepoStub,
) *AuthHandler {
	t.Helper()
	cfg := &config.Config{
		JWT: config.JWTConfig{
			Secret:     "test-secret",
			ExpireHour: 1,
		},
		Default: config.DefaultConfig{
			UserBalance:     3.5,
			UserConcurrency: 2,
		},
	}
	settingSvc := service.NewSettingService(&oauthPendingFlowSettingRepoStub{values: settings}, cfg)
	authSvc := service.NewAuthService(
		nil, // entClient: keeps post-register bootstrap a no-op
		userRepo,
		nil, // redeemRepo
		nil, // refreshTokenCache: handler falls back to access token only
		cfg,
		settingSvc,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		quotaRepo,
	)
	return NewAuthHandler(cfg, authSvc, nil, settingSvc, nil, nil, nil, nil)
}

func postRegister(t *testing.T, h *AuthHandler, body string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/auth/register", bytes.NewReader([]byte(body)))
	c.Request.Header.Set("Content-Type", "application/json")
	h.Register(c)
	return recorder
}

func TestAuthHandlerRegisterCreatesQuotaRowsForConfiguredPlatforms(t *testing.T) {
	userRepo := newRegisterQuotaUserRepoStub(4242)
	quotaRepo := &registerQuotaRepoStub{}
	h := newRegisterQuotaAuthHandler(t, map[string]string{
		service.SettingKeyRegistrationEnabled: "true",
		service.SettingKeyDefaultPlatformQuotas: `{
			"anthropic": {"daily": 5},
			"grok": {"monthly": 0},
			"openai": {},
			"gemini": {"daily": 0, "weekly": 0, "monthly": 0}
		}`,
	}, userRepo, quotaRepo)

	recorder := postRegister(t, h, `{"email":"http-new@test.com","password":"password123"}`)

	require.Equal(t, http.StatusOK, recorder.Code)

	var resp struct {
		Code int `json:"code"`
		Data struct {
			AccessToken string `json:"access_token"`
			User        struct {
				ID    int64  `json:"id"`
				Email string `json:"email"`
			} `json:"user"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &resp))
	require.Equal(t, 0, resp.Code)
	require.Equal(t, int64(4242), resp.Data.User.ID)
	require.Equal(t, "http-new@test.com", resp.Data.User.Email)

	require.Len(t, userRepo.created, 1, "handler must create exactly one user")
	require.Len(t, quotaRepo.bulkInsertCalls, 1, "registration must snapshot quota defaults exactly once")

	records := quotaRepo.bulkInsertCalls[0]
	byPlatform := make(map[string]service.UserPlatformQuotaRecord, len(records))
	for _, rec := range records {
		byPlatform[rec.Platform] = rec
	}
	require.Len(t, records, 3, "only platforms with at least one configured limit get a row")
	require.NotContains(t, byPlatform, "openai", "empty quota object is unconfigured")
	require.Contains(t, byPlatform, "anthropic")
	require.Contains(t, byPlatform, "grok", "explicit 0 counts as configured")
	require.Contains(t, byPlatform, "gemini", "explicit zeros count as configured")

	anthropic := byPlatform["anthropic"]
	require.Equal(t, int64(4242), anthropic.UserID)
	require.NotNil(t, anthropic.DailyLimitUSD)
	require.InDelta(t, 5.0, *anthropic.DailyLimitUSD, 1e-9)
	require.Nil(t, anthropic.WeeklyLimitUSD)
	require.Nil(t, anthropic.MonthlyLimitUSD)

	grok := byPlatform["grok"]
	require.NotNil(t, grok.MonthlyLimitUSD)
	require.InDelta(t, 0.0, *grok.MonthlyLimitUSD, 1e-9)
}

func TestAuthHandlerRegisterNoQuotaRowsWhenNoLimitsConfigured(t *testing.T) {
	userRepo := newRegisterQuotaUserRepoStub(4243)
	quotaRepo := &registerQuotaRepoStub{}
	h := newRegisterQuotaAuthHandler(t, map[string]string{
		service.SettingKeyRegistrationEnabled: "true",
	}, userRepo, quotaRepo)

	recorder := postRegister(t, h, `{"email":"http-noquota@test.com","password":"password123"}`)

	require.Equal(t, http.StatusOK, recorder.Code)
	require.Len(t, userRepo.created, 1)
	require.Empty(t, quotaRepo.bulkInsertCalls, "unconfigured platforms must not create quota rows")
}

func TestAuthHandlerRegisterRejectedDoesNotTouchQuotaRepository(t *testing.T) {
	userRepo := newRegisterQuotaUserRepoStub(4244)
	quotaRepo := &registerQuotaRepoStub{}
	h := newRegisterQuotaAuthHandler(t, map[string]string{
		service.SettingKeyRegistrationEnabled:   "false",
		service.SettingKeyDefaultPlatformQuotas: `{"anthropic": {"daily": 5}}`,
	}, userRepo, quotaRepo)

	recorder := postRegister(t, h, `{"email":"http-rejected@test.com","password":"password123"}`)

	require.Equal(t, http.StatusForbidden, recorder.Code)
	require.True(t, strings.Contains(recorder.Body.String(), "REGISTRATION_DISABLED"))
	require.Empty(t, userRepo.created)
	require.Empty(t, quotaRepo.bulkInsertCalls)
}

func TestAuthHandlerRegisterQuotaSnapshotFailureIsFailOpen(t *testing.T) {
	userRepo := newRegisterQuotaUserRepoStub(4245)
	quotaRepo := &registerQuotaRepoStub{bulkInsertErr: context.DeadlineExceeded}
	h := newRegisterQuotaAuthHandler(t, map[string]string{
		service.SettingKeyRegistrationEnabled:   "true",
		service.SettingKeyDefaultPlatformQuotas: `{"anthropic": {"daily": 5}}`,
	}, userRepo, quotaRepo)

	recorder := postRegister(t, h, `{"email":"http-failopen@test.com","password":"password123"}`)

	require.Equal(t, http.StatusOK, recorder.Code, "quota snapshot failure must not fail registration")
	require.Len(t, quotaRepo.bulkInsertCalls, 1)
	require.Len(t, userRepo.created, 1)
}
