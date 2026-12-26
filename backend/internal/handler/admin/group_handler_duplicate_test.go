package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// dupHandlerAdmin records duplicate calls and returns configured results.
type dupHandlerAdmin struct {
	*stubAdminService
	mu           sync.Mutex
	dupCalls     []string
	recoverCalls []string
	dupErr       error
	recoverGroup *service.Group
	recoverErr   error
	dupGroup     *service.Group
}

func (a *dupHandlerAdmin) DuplicateGroup(ctx context.Context, sourceID int64, actorScope, operationKey string) (*service.Group, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.dupCalls = append(a.dupCalls, actorScope+"|"+operationKey)
	return a.dupGroup, a.dupErr
}

func (a *dupHandlerAdmin) RecoverDuplicateGroup(ctx context.Context, sourceID int64, actorScope, operationKey string) (*service.Group, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.recoverCalls = append(a.recoverCalls, actorScope+"|"+operationKey)
	return a.recoverGroup, a.recoverErr
}

// dupStoreDownRepo fails CreateProcessing so the coordinator reports
// ErrIdempotencyStoreUnavail, which is the recovery trigger.
type dupStoreDownRepo struct {
	service.IdempotencyRepository
}

func (dupStoreDownRepo) CreateProcessing(ctx context.Context, record *service.IdempotencyRecord) (bool, error) {
	return false, context.DeadlineExceeded
}

func dupTestRouter(h *GroupHandler, userID int64) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: userID})
		c.Next()
	})
	r.POST("/admin/groups/:id/duplicate", h.Duplicate)
	return r
}

func dupTestDo(t *testing.T, r *gin.Engine, path, key string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, nil)
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func dupInstallCoordinator(t *testing.T, repo service.IdempotencyRepository) {
	t.Helper()
	prev := service.DefaultIdempotencyCoordinator()
	service.SetDefaultIdempotencyCoordinator(service.NewIdempotencyCoordinator(repo, service.IdempotencyConfig{}))
	t.Cleanup(func() { service.SetDefaultIdempotencyCoordinator(prev) })
}

func TestGroupDuplicate_NoCoordinatorForwardsScopeAndKey(t *testing.T) {
	prev := service.DefaultIdempotencyCoordinator()
	service.SetDefaultIdempotencyCoordinator(nil)
	t.Cleanup(func() { service.SetDefaultIdempotencyCoordinator(prev) })

	svc := &dupHandlerAdmin{stubAdminService: &stubAdminService{}, dupGroup: &service.Group{ID: 3, Name: "Source Copy 1"}}
	r := dupTestRouter(NewGroupHandler(svc, nil, nil), 7)

	w := dupTestDo(t, r, "/admin/groups/3/duplicate", "  key-1  ")
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if len(svc.dupCalls) != 1 || svc.dupCalls[0] != "admin:7|key-1" {
		t.Fatalf("dupCalls=%v", svc.dupCalls)
	}
	if w.Header().Get("X-Idempotency-Recovered") != "" || w.Header().Get("X-Idempotency-Replayed") != "" {
		t.Fatalf("unexpected idempotency headers: %v", w.Header())
	}
}

func TestGroupDuplicate_RejectsMissingKeyAndInvalidID(t *testing.T) {
	svc := &dupHandlerAdmin{stubAdminService: &stubAdminService{}}
	r := dupTestRouter(NewGroupHandler(svc, nil, nil), 7)

	if w := dupTestDo(t, r, "/admin/groups/3/duplicate", "   "); w.Code != http.StatusBadRequest {
		t.Fatalf("missing key status=%d", w.Code)
	}
	if w := dupTestDo(t, r, "/admin/groups/0/duplicate", "k"); w.Code != http.StatusBadRequest {
		t.Fatalf("group 0 status=%d", w.Code)
	}
	if w := dupTestDo(t, r, "/admin/groups/-2/duplicate", "k"); w.Code != http.StatusBadRequest {
		t.Fatalf("negative id status=%d", w.Code)
	}
	if len(svc.dupCalls) != 0 {
		t.Fatalf("service must not be called, dupCalls=%v", svc.dupCalls)
	}
}

func TestGroupDuplicate_StoreUnavailableRecoversScopedCopy(t *testing.T) {
	dupInstallCoordinator(t, dupStoreDownRepo{})

	svc := &dupHandlerAdmin{
		stubAdminService: &stubAdminService{},
		recoverGroup:     &service.Group{ID: 9, Name: "Recovered Copy"},
	}
	r := dupTestRouter(NewGroupHandler(svc, nil, nil), 7)

	w := dupTestDo(t, r, "/admin/groups/3/duplicate", "retry-key")
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if w.Header().Get("X-Idempotency-Recovered") != "true" {
		t.Fatalf("missing X-Idempotency-Recovered: %v", w.Header())
	}
	if len(svc.recoverCalls) != 1 || svc.recoverCalls[0] != "admin:7|retry-key" {
		t.Fatalf("recoverCalls=%v", svc.recoverCalls)
	}
	if len(svc.dupCalls) != 0 {
		t.Fatalf("duplicate must not run when the store is down, dupCalls=%v", svc.dupCalls)
	}
	if !strings.Contains(w.Body.String(), "Recovered Copy") {
		t.Fatalf("response is not the hydrated copy: %s", w.Body.String())
	}
}

func TestGroupDuplicate_RecoveryMissReturnsOriginalError(t *testing.T) {
	dupInstallCoordinator(t, dupStoreDownRepo{})

	svc := &dupHandlerAdmin{stubAdminService: &stubAdminService{}, recoverErr: service.ErrGroupNotFound}
	r := dupTestRouter(NewGroupHandler(svc, nil, nil), 7)

	w := dupTestDo(t, r, "/admin/groups/3/duplicate", "retry-key")
	if w.Header().Get("X-Idempotency-Recovered") != "" {
		t.Fatalf("recovered header must not be set on a recovery miss: %v", w.Header())
	}
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected original store-unavailable 503, got %d body=%s", w.Code, w.Body.String())
	}
}

func TestGroupDuplicate_ConcurrentStoreUnavailableReturns503WithoutCopy(t *testing.T) {
	dupInstallCoordinator(t, dupStoreDownRepo{})
	svc := &dupHandlerAdmin{stubAdminService: &stubAdminService{}, recoverErr: service.ErrGroupNotFound}
	r := dupTestRouter(NewGroupHandler(svc, nil, nil), 7)

	const workers = 12
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			<-start
			w := dupTestDo(t, r, "/admin/groups/3/duplicate", "concurrent-store-down")
			if w.Code != http.StatusServiceUnavailable {
				t.Errorf("status=%d, want 503; body=%s", w.Code, w.Body.String())
			}
		})
	}
	close(start)
	wg.Wait()

	if len(svc.dupCalls) != 0 || len(svc.recoverCalls) != workers {
		t.Fatalf("duplicate calls=%d, recovery calls=%d; want 0 and %d", len(svc.dupCalls), len(svc.recoverCalls), workers)
	}
	for _, call := range svc.recoverCalls {
		if call != "admin:7|concurrent-store-down" {
			t.Errorf("unexpected recovery scope or key: %q", call)
		}
	}
}

func TestAdminActorScopeFallsBackToAdminZero(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	if got := adminActorScope(c); got != "admin:0" {
		t.Fatalf("no subject: got %q", got)
	}
	c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 42})
	if got := adminActorScope(c); got != "admin:42" {
		t.Fatalf("subject 42: got %q", got)
	}
}
