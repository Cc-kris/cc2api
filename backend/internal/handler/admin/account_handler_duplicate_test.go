package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// accountDupAdmin records account duplicate calls and returns configured results.
type accountDupAdmin struct {
	*stubAdminService
	dupCalls      []string
	recoverCalls  []string
	dupErr        error
	recoverResult *service.Account
	recoverErr    error
	dupResult     *service.Account
}

func (a *accountDupAdmin) DuplicateAccount(_ context.Context, _ int64, actorScope, operationKey string, _ *int64) (*service.Account, error) {
	a.dupCalls = append(a.dupCalls, actorScope+"|"+operationKey)
	return a.dupResult, a.dupErr
}

func (a *accountDupAdmin) RecoverDuplicateAccount(_ context.Context, _ int64, actorScope, operationKey string) (*service.Account, error) {
	a.recoverCalls = append(a.recoverCalls, actorScope+"|"+operationKey)
	return a.recoverResult, a.recoverErr
}

func accountDupRouter(h *AccountHandler, userID int64) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: userID})
		c.Next()
	})
	r.POST("/admin/accounts/:id/duplicate", h.Duplicate)
	return r
}

func accountDupDo(t *testing.T, r *gin.Engine, path, key string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, nil)
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func accountDupCopy() *service.Account {
	return &service.Account{
		ID:          8,
		Name:        "Source (Copy)",
		Platform:    "openai",
		Type:        service.AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "sk-PLAIN-SECRET-VALUE"},
		Status:      service.StatusDisabled,
		Schedulable: false,
	}
}

func TestAccountDuplicate_ForwardsScopeAndKeyWithoutLeakingCredentials(t *testing.T) {
	prev := service.DefaultIdempotencyCoordinator()
	service.SetDefaultIdempotencyCoordinator(nil)
	t.Cleanup(func() { service.SetDefaultIdempotencyCoordinator(prev) })

	svc := &accountDupAdmin{stubAdminService: &stubAdminService{}, dupResult: accountDupCopy()}
	r := accountDupRouter(&AccountHandler{adminService: svc}, 7)

	w := accountDupDo(t, r, "/admin/accounts/3/duplicate", "  key-1  ")
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if len(svc.dupCalls) != 1 || svc.dupCalls[0] != "admin:7|key-1" {
		t.Fatalf("dupCalls=%v", svc.dupCalls)
	}
	if strings.Contains(w.Body.String(), "sk-PLAIN-SECRET-VALUE") {
		t.Fatalf("response leaked credential plaintext: %s", w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "Source (Copy)") {
		t.Fatalf("response is not the copy: %s", w.Body.String())
	}
	if w.Header().Get("X-Idempotency-Recovered") != "" || w.Header().Get("X-Idempotency-Replayed") != "" {
		t.Fatalf("unexpected idempotency headers: %v", w.Header())
	}
}

func TestAccountDuplicate_RejectsMissingKeyAndInvalidID(t *testing.T) {
	svc := &accountDupAdmin{stubAdminService: &stubAdminService{}}
	r := accountDupRouter(&AccountHandler{adminService: svc}, 7)

	if w := accountDupDo(t, r, "/admin/accounts/3/duplicate", "   "); w.Code != http.StatusBadRequest {
		t.Fatalf("missing key status=%d", w.Code)
	}
	if w := accountDupDo(t, r, "/admin/accounts/0/duplicate", "k"); w.Code != http.StatusBadRequest {
		t.Fatalf("account 0 status=%d", w.Code)
	}
	if w := accountDupDo(t, r, "/admin/accounts/-2/duplicate", "k"); w.Code != http.StatusBadRequest {
		t.Fatalf("negative id status=%d", w.Code)
	}
	if len(svc.dupCalls) != 0 {
		t.Fatalf("service must not be called, dupCalls=%v", svc.dupCalls)
	}
}

func TestAccountDuplicate_DeletedSourceReturnsConflict(t *testing.T) {
	prev := service.DefaultIdempotencyCoordinator()
	service.SetDefaultIdempotencyCoordinator(nil)
	t.Cleanup(func() { service.SetDefaultIdempotencyCoordinator(prev) })

	svc := &accountDupAdmin{stubAdminService: &stubAdminService{}, dupErr: service.ErrAccountDuplicateSourceDeleted}
	r := accountDupRouter(&AccountHandler{adminService: svc}, 7)

	w := accountDupDo(t, r, "/admin/accounts/3/duplicate", "old-key")
	if w.Code != http.StatusConflict {
		t.Fatalf("expected 409, got %d body=%s", w.Code, w.Body.String())
	}
}

// AC234：幂等存储不可用且没有已提交副本 → 原样返回 503，不建副本。
func TestAccountDuplicate_StoreUnavailableWithoutCopyReturns503(t *testing.T) {
	dupInstallCoordinator(t, dupStoreDownRepo{})

	svc := &accountDupAdmin{stubAdminService: &stubAdminService{}}
	r := accountDupRouter(&AccountHandler{adminService: svc}, 7)

	w := accountDupDo(t, r, "/admin/accounts/3/duplicate", "fresh-key")
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d body=%s", w.Code, w.Body.String())
	}
	if w.Header().Get("X-Idempotency-Recovered") != "" {
		t.Fatalf("unexpected recovery header: %v", w.Header())
	}
	if len(svc.dupCalls) != 0 {
		t.Fatalf("duplicate must not run when the store is down, dupCalls=%v", svc.dupCalls)
	}
}

// 副本已在协调器里成功提交但后来被删除：旧 key 必须返回 409，而不是回放 200。
func TestAccountDuplicate_DeletedCopyConflictsBeforeReplay(t *testing.T) {
	prev := service.DefaultIdempotencyCoordinator()
	service.SetDefaultIdempotencyCoordinator(nil)
	t.Cleanup(func() { service.SetDefaultIdempotencyCoordinator(prev) })

	svc := &accountDupAdmin{
		stubAdminService: &stubAdminService{},
		recoverErr:       service.ErrAccountDuplicateCopyDeleted,
	}
	r := accountDupRouter(&AccountHandler{adminService: svc}, 7)

	w := accountDupDo(t, r, "/admin/accounts/3/duplicate", "key-1")
	if w.Code != http.StatusConflict {
		t.Fatalf("expected 409, got %d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "ACCOUNT_DUPLICATE_COPY_DELETED") {
		t.Fatalf("unexpected body: %s", w.Body.String())
	}
	if len(svc.dupCalls) != 0 {
		t.Fatalf("duplicate must not run when recovery reports a deleted copy, dupCalls=%v", svc.dupCalls)
	}
}

// 已提交副本在协调器回放前被认领：幂等存储不可用也不会重复建副本。
func TestAccountDuplicate_StoreUnavailableRecoversCommittedCopy(t *testing.T) {
	dupInstallCoordinator(t, dupStoreDownRepo{})

	svc := &accountDupAdmin{stubAdminService: &stubAdminService{}, recoverResult: accountDupCopy()}
	r := accountDupRouter(&AccountHandler{adminService: svc}, 7)

	w := accountDupDo(t, r, "/admin/accounts/3/duplicate", "retry-key")
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if w.Header().Get("X-Idempotency-Replayed") != "true" {
		t.Fatalf("missing X-Idempotency-Replayed: %v", w.Header())
	}
	if len(svc.recoverCalls) != 1 || svc.recoverCalls[0] != "admin:7|retry-key" {
		t.Fatalf("recoverCalls=%v", svc.recoverCalls)
	}
	if len(svc.dupCalls) != 0 {
		t.Fatalf("duplicate must not run when the store is down, dupCalls=%v", svc.dupCalls)
	}
	if strings.Contains(w.Body.String(), "sk-PLAIN-SECRET-VALUE") {
		t.Fatalf("recovered response leaked credential plaintext: %s", w.Body.String())
	}
}
