package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
	"github.com/pquerna/otp/totp"
	"github.com/stretchr/testify/require"
)

type auditLogRepoStub struct {
	logs          []*service.AuditLog
	lastFilter    *service.AuditLogFilter
	truncated     bool
	insertedTrace *service.AuditLog
	listErr       error
	getErr        error
	clearErr      error
}

func (r *auditLogRepoStub) BatchInsert(_ context.Context, logs []*service.AuditLog) (int64, error) {
	r.logs = append(r.logs, logs...)
	return int64(len(logs)), nil
}

func (r *auditLogRepoStub) Insert(_ context.Context, log *service.AuditLog) error {
	r.insertedTrace = log
	r.logs = append(r.logs, log)
	return nil
}

func (r *auditLogRepoStub) List(_ context.Context, filter *service.AuditLogFilter) (*service.AuditLogList, error) {
	r.lastFilter = filter
	if r.listErr != nil {
		return nil, r.listErr
	}
	return &service.AuditLogList{
		Logs:     r.logs,
		Total:    len(r.logs),
		Page:     filter.Page,
		PageSize: filter.PageSize,
	}, nil
}

func (r *auditLogRepoStub) GetByID(_ context.Context, id int64) (*service.AuditLog, error) {
	if r.getErr != nil {
		return nil, r.getErr
	}
	for _, item := range r.logs {
		if item.ID == id {
			return item, nil
		}
	}
	return nil, service.ErrAuditLogNotFound
}

func (r *auditLogRepoStub) Count(_ context.Context) (int64, error) {
	if r.clearErr != nil {
		return 0, r.clearErr
	}
	return int64(len(r.logs)), nil
}

func (r *auditLogRepoStub) TruncateAll(_ context.Context) error {
	if r.clearErr != nil {
		return r.clearErr
	}
	r.truncated = true
	r.logs = nil
	return nil
}

func (r *auditLogRepoStub) DeleteBefore(_ context.Context, _ time.Time, _ int) (int64, error) {
	return 0, nil
}

type auditTotpCacheStub struct {
	service.TotpCache
	attempts int
}

func (c *auditTotpCacheStub) GetVerifyAttempts(_ context.Context, _ int64) (int, error) {
	return c.attempts, nil
}

func (c *auditTotpCacheStub) IncrementVerifyAttempts(_ context.Context, _ int64) (int, error) {
	c.attempts++
	return c.attempts, nil
}

func (c *auditTotpCacheStub) ClearVerifyAttempts(_ context.Context, _ int64) error {
	c.attempts = 0
	return nil
}

type auditPassthroughEncryptor struct{}

func (auditPassthroughEncryptor) Encrypt(plaintext string) (string, error)  { return plaintext, nil }
func (auditPassthroughEncryptor) Decrypt(ciphertext string) (string, error) { return ciphertext, nil }

func newTestAuditLogHandler(repo *auditLogRepoStub, user *service.User) *AuditLogHandler {
	gin.SetMode(gin.TestMode)
	auditSvc := service.NewAuditLogService(repo, nil)
	userRepo := &stepUpSwitchUserRepoStub{user: user}
	totpSvc := service.NewTotpService(userRepo, auditPassthroughEncryptor{}, &auditTotpCacheStub{}, nil, nil, nil)
	return NewAuditLogHandler(auditSvc, totpSvc)
}

func TestAuditLogHandlerListFiltersAndValidation(t *testing.T) {
	repo := &auditLogRepoStub{
		logs: []*service.AuditLog{
			{ID: 1, Action: "admin.settings.update", Method: http.MethodPut, Path: "/api/v1/admin/settings", StatusCode: 200},
		},
	}
	h := newTestAuditLogHandler(repo, &service.User{ID: 1, Role: service.RoleAdmin})

	// Valid query with all filters and page_size > 200 (capped at 200)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet,
		"/api/v1/admin/audit-logs?page=2&page_size=500&actor_user_id=7&actor_email=admin@example.com&auth_method=jwt&action=settings&method=PUT&client_ip=1.2.3.4&success=true&q=update&start_time=2026-12-01T00:00:00Z&end_time=2026-12-07T00:00:00Z",
		nil)
	h.List(c)

	require.Equal(t, http.StatusOK, rec.Code)
	require.NotNil(t, repo.lastFilter)
	require.Equal(t, 2, repo.lastFilter.Page)
	require.Equal(t, 200, repo.lastFilter.PageSize)
	require.NotNil(t, repo.lastFilter.ActorUserID)
	require.Equal(t, int64(7), *repo.lastFilter.ActorUserID)
	require.Equal(t, "admin@example.com", repo.lastFilter.ActorEmail)
	require.Equal(t, "jwt", repo.lastFilter.AuthMethod)
	require.Equal(t, "settings", repo.lastFilter.Action)
	require.Equal(t, "PUT", repo.lastFilter.Method)
	require.Equal(t, "1.2.3.4", repo.lastFilter.ClientIP)
	require.Equal(t, "update", repo.lastFilter.Query)
	require.NotNil(t, repo.lastFilter.Success)
	require.True(t, *repo.lastFilter.Success)
	require.NotNil(t, repo.lastFilter.StartTime)
	require.NotNil(t, repo.lastFilter.EndTime)

	// Invalid actor_user_id
	recBadUser := httptest.NewRecorder()
	cBadUser, _ := gin.CreateTestContext(recBadUser)
	cBadUser.Request = httptest.NewRequest(http.MethodGet, "/api/v1/admin/audit-logs?actor_user_id=abc", nil)
	h.List(cBadUser)
	require.Equal(t, http.StatusBadRequest, recBadUser.Code)

	// Invalid start_time
	recBadStart := httptest.NewRecorder()
	cBadStart, _ := gin.CreateTestContext(recBadStart)
	cBadStart.Request = httptest.NewRequest(http.MethodGet, "/api/v1/admin/audit-logs?start_time=not-a-time", nil)
	h.List(cBadStart)
	require.Equal(t, http.StatusBadRequest, recBadStart.Code)

	// Invalid end_time
	recBadEnd := httptest.NewRecorder()
	cBadEnd, _ := gin.CreateTestContext(recBadEnd)
	cBadEnd.Request = httptest.NewRequest(http.MethodGet, "/api/v1/admin/audit-logs?end_time=2026-12-07", nil)
	h.List(cBadEnd)
	require.Equal(t, http.StatusBadRequest, recBadEnd.Code)
}

func TestAuditLogHandlerGet(t *testing.T) {
	repo := &auditLogRepoStub{
		logs: []*service.AuditLog{
			{ID: 42, Action: "admin.users.update", RequestBody: `{"email":"a@b.com"}`},
		},
	}
	h := newTestAuditLogHandler(repo, &service.User{ID: 1, Role: service.RoleAdmin})

	// Found
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Params = gin.Params{{Key: "id", Value: "42"}}
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/admin/audit-logs/42", nil)
	h.Get(c)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), "admin.users.update")
	require.Contains(t, rec.Body.String(), "request_body")

	// Invalid ID
	recBad := httptest.NewRecorder()
	cBad, _ := gin.CreateTestContext(recBad)
	cBad.Params = gin.Params{{Key: "id", Value: "0"}}
	cBad.Request = httptest.NewRequest(http.MethodGet, "/api/v1/admin/audit-logs/0", nil)
	h.Get(cBad)
	require.Equal(t, http.StatusBadRequest, recBad.Code)

	// Not found
	recMissing := httptest.NewRecorder()
	cMissing, _ := gin.CreateTestContext(recMissing)
	cMissing.Params = gin.Params{{Key: "id", Value: "999"}}
	cMissing.Request = httptest.NewRequest(http.MethodGet, "/api/v1/admin/audit-logs/999", nil)
	h.Get(cMissing)
	require.Equal(t, http.StatusNotFound, recMissing.Code)
}

func TestAuditLogHandlerClearRejectsMachineCredentials(t *testing.T) {
	cases := []struct {
		authMethod string
		wantReason string
	}{
		{service.AuditAuthMethodAdminAPIKey, "STEP_UP_ADMIN_API_KEY_FORBIDDEN"},
		{service.AuditAuthMethodMCPOAuth, "STEP_UP_MCP_OAUTH_FORBIDDEN"},
		{"service_token", "STEP_UP_MACHINE_CREDENTIAL_FORBIDDEN"},
	}

	for _, tc := range cases {
		repo := &auditLogRepoStub{logs: []*service.AuditLog{{ID: 1}}}
		h := newTestAuditLogHandler(repo, &service.User{ID: 1, Role: service.RoleAdmin, TotpEnabled: true})

		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/audit-logs/clear", bytes.NewBufferString(`{"totp_code":"123456"}`))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set("auth_method", tc.authMethod)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})

		h.Clear(c)
		require.Equal(t, http.StatusForbidden, rec.Code)
		require.Contains(t, rec.Body.String(), tc.wantReason)
		require.False(t, repo.truncated)
	}
}

func TestAuditLogHandlerClearValidationAndTotpChecks(t *testing.T) {
	secret := "JBSWY3DPEHPK3PXP"

	// Unauthenticated
	repo := &auditLogRepoStub{logs: []*service.AuditLog{{ID: 1}}}
	h := newTestAuditLogHandler(repo, &service.User{ID: 1, Role: service.RoleAdmin, TotpEnabled: true, TotpSecretEncrypted: &secret})
	recUnauth := httptest.NewRecorder()
	cUnauth, _ := gin.CreateTestContext(recUnauth)
	cUnauth.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/audit-logs/clear", bytes.NewBufferString(`{"totp_code":"123456"}`))
	cUnauth.Request.Header.Set("Content-Type", "application/json")
	h.Clear(cUnauth)
	require.Equal(t, http.StatusUnauthorized, recUnauth.Code)

	// Missing totp_code
	recNoCode := httptest.NewRecorder()
	cNoCode, _ := gin.CreateTestContext(recNoCode)
	cNoCode.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/audit-logs/clear", bytes.NewBufferString(`{}`))
	cNoCode.Request.Header.Set("Content-Type", "application/json")
	cNoCode.Set("auth_method", service.AuditAuthMethodJWT)
	cNoCode.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})
	h.Clear(cNoCode)
	require.Equal(t, http.StatusBadRequest, recNoCode.Code)
	require.Contains(t, recNoCode.Body.String(), "TOTP_CODE_REQUIRED")

	// TOTP not enabled
	hNoTotp := newTestAuditLogHandler(repo, &service.User{ID: 1, Role: service.RoleAdmin, TotpEnabled: false})
	recNoTotp := httptest.NewRecorder()
	cNoTotp, _ := gin.CreateTestContext(recNoTotp)
	cNoTotp.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/audit-logs/clear", bytes.NewBufferString(`{"totp_code":"123456"}`))
	cNoTotp.Request.Header.Set("Content-Type", "application/json")
	cNoTotp.Set("auth_method", service.AuditAuthMethodJWT)
	cNoTotp.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})
	hNoTotp.Clear(cNoTotp)
	require.Equal(t, http.StatusBadRequest, recNoTotp.Code)
	require.Contains(t, recNoTotp.Body.String(), "TOTP_NOT_SETUP")
	require.False(t, repo.truncated)

	// Invalid TOTP code
	recInvalid := httptest.NewRecorder()
	cInvalid, _ := gin.CreateTestContext(recInvalid)
	cInvalid.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/audit-logs/clear", bytes.NewBufferString(`{"totp_code":"000000"}`))
	cInvalid.Request.Header.Set("Content-Type", "application/json")
	cInvalid.Set("auth_method", service.AuditAuthMethodJWT)
	cInvalid.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})
	h.Clear(cInvalid)
	require.Equal(t, http.StatusBadRequest, recInvalid.Code)
	require.Contains(t, recInvalid.Body.String(), "TOTP_INVALID_CODE")
	require.False(t, repo.truncated)
}

func TestAuditLogHandlerClearSuccessWritesTraceAndSkipsMiddlewareAudit(t *testing.T) {
	secret := "JBSWY3DPEHPK3PXP"
	code, err := totp.GenerateCode(secret, time.Now())
	require.NoError(t, err)

	repo := &auditLogRepoStub{
		logs: []*service.AuditLog{
			{ID: 1, Action: "admin.users.update"},
			{ID: 2, Action: "admin.settings.update"},
		},
	}
	h := newTestAuditLogHandler(repo, &service.User{ID: 9, Role: service.RoleAdmin, TotpEnabled: true, TotpSecretEncrypted: &secret})

	router := gin.New()
	router.POST("/api/v1/admin/audit-logs/clear", func(c *gin.Context) {
		c.Set("auth_method", service.AuditAuthMethodJWT)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 9})
		c.Set(middleware.ContextKeyAuthEmail, "root@example.com")
		c.Set(string(middleware.ContextKeyUserRole), service.RoleAdmin)
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.RequestID, "req-clear-1"))
		c.Next()
	}, h.Clear)

	body, err := json.Marshal(map[string]string{"totp_code": code})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/audit-logs/clear", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "AuditTestBrowser/1.0")
	req.RemoteAddr = "198.51.100.10:54321"

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"deleted":2`)
	require.True(t, repo.truncated)
	require.NotNil(t, repo.insertedTrace)
	require.Equal(t, service.AuditActionAuditLogClear, repo.insertedTrace.Action)
	require.NotNil(t, repo.insertedTrace.ActorUserID)
	require.Equal(t, int64(9), *repo.insertedTrace.ActorUserID)
	require.Equal(t, "root@example.com", repo.insertedTrace.ActorEmail)
	require.Equal(t, service.RoleAdmin, repo.insertedTrace.ActorRole)
	require.Equal(t, service.AuditAuthMethodJWT, repo.insertedTrace.AuthMethod)
	require.Equal(t, "/api/v1/admin/audit-logs/clear", repo.insertedTrace.Path)
	require.Equal(t, "req-clear-1", repo.insertedTrace.RequestID)
	require.Equal(t, "198.51.100.10", repo.insertedTrace.ClientIP)
	require.Equal(t, "AuditTestBrowser/1.0", repo.insertedTrace.UserAgent)
	require.Equal(t, int64(2), repo.insertedTrace.Extra["deleted_rows"])
	require.Len(t, repo.logs, 1)
}
