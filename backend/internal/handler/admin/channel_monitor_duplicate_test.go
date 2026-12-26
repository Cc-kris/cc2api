//go:build unit

package admin

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// monitorDupRepo is an in-memory double implementing the optional duplicate
// repository extension alongside the monitor repository interface.
type monitorDupRepo struct {
	service.ChannelMonitorRepository
	monitors   map[int64]*service.ChannelMonitor
	operations map[string]*service.AdminDuplicateOperation
	nextID     int64
}

func newMonitorDupRepo() *monitorDupRepo {
	return &monitorDupRepo{
		monitors: map[int64]*service.ChannelMonitor{
			1: {
				ID: 1, Name: "prod", Provider: service.MonitorProviderOpenAI, Mode: service.MonitorModeActive,
				Endpoint: "https://192.0.2.10", APIKey: "enc:static:synthetic-key", PrimaryModel: "test-model",
				IntervalSeconds: 60, Enabled: true,
			},
		},
		operations: map[string]*service.AdminDuplicateOperation{},
		nextID:     1,
	}
}

func (r *monitorDupRepo) GetByID(_ context.Context, id int64) (*service.ChannelMonitor, error) {
	m, ok := r.monitors[id]
	if !ok {
		return nil, service.ErrChannelMonitorNotFound
	}
	copy := *m
	return &copy, nil
}

func (r *monitorDupRepo) FindDuplicateOperation(_ context.Context, operationID string) (*service.AdminDuplicateOperation, error) {
	op, ok := r.operations[operationID]
	if !ok {
		return nil, nil
	}
	copy := *op
	return &copy, nil
}

func (r *monitorDupRepo) CreateDuplicateCopy(_ context.Context, monitor *service.ChannelMonitor, operation *service.AdminDuplicateOperation) error {
	r.nextID++
	monitor.ID = r.nextID
	copy := *monitor
	r.monitors[monitor.ID] = &copy
	r.operations[operation.OperationID] = &service.AdminDuplicateOperation{
		OperationID: operation.OperationID, ResourceKind: operation.ResourceKind,
		Fingerprint: operation.Fingerprint, TargetID: monitor.ID,
	}
	return nil
}

type monitorDupEncryptor struct{ counter int }

func (e *monitorDupEncryptor) Encrypt(plaintext string) (string, error) {
	e.counter++
	return fmt.Sprintf("enc:%d:%s", e.counter, plaintext), nil
}

func (e *monitorDupEncryptor) Decrypt(ciphertext string) (string, error) {
	parts := strings.SplitN(ciphertext, ":", 3)
	if len(parts) != 3 {
		return "", fmt.Errorf("cannot decrypt")
	}
	return parts[2], nil
}

func monitorDupRouter(t *testing.T, repo service.ChannelMonitorRepository) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	handler := NewChannelMonitorHandler(service.NewChannelMonitorService(repo, &monitorDupEncryptor{}, nil), nil)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 9})
		c.Next()
	})
	r.POST("/monitors/:id/duplicate", handler.Duplicate)
	return r
}

func monitorDupDo(t *testing.T, r *gin.Engine, path, key string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, nil)
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// AC52：复制成功后返回 200，副本停用，响应只有脱敏 key，不含明文。
func TestMonitorDuplicate_ForwardsScopeAndHidesKey(t *testing.T) {
	prev := service.DefaultIdempotencyCoordinator()
	service.SetDefaultIdempotencyCoordinator(nil)
	t.Cleanup(func() { service.SetDefaultIdempotencyCoordinator(prev) })

	repo := newMonitorDupRepo()
	r := monitorDupRouter(t, repo)
	w := monitorDupDo(t, r, "/monitors/1/duplicate", "key-1")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	body := w.Body.String()
	require.NotContains(t, body, "synthetic-key", "response must not contain the plaintext api key")
	require.Contains(t, body, `"api_key_masked"`)
	require.Contains(t, body, `"enabled":false`)
	require.Contains(t, body, "prod (Copy)")
	require.Len(t, repo.monitors, 2)
}

// AC234：缺 Idempotency-Key → 400。
func TestMonitorDuplicate_RejectsMissingKey(t *testing.T) {
	prev := service.DefaultIdempotencyCoordinator()
	service.SetDefaultIdempotencyCoordinator(nil)
	t.Cleanup(func() { service.SetDefaultIdempotencyCoordinator(prev) })

	r := monitorDupRouter(t, newMonitorDupRepo())
	require.Equal(t, http.StatusBadRequest, monitorDupDo(t, r, "/monitors/1/duplicate", "").Code)
	require.Equal(t, http.StatusBadRequest, monitorDupDo(t, r, "/monitors/1/duplicate", "   ").Code)
}

// AC234：非法 ID → 400，不落库。
func TestMonitorDuplicate_RejectsInvalidID(t *testing.T) {
	prev := service.DefaultIdempotencyCoordinator()
	service.SetDefaultIdempotencyCoordinator(nil)
	t.Cleanup(func() { service.SetDefaultIdempotencyCoordinator(prev) })

	repo := newMonitorDupRepo()
	r := monitorDupRouter(t, repo)
	for _, path := range []string{"/monitors/abc/duplicate", "/monitors/0/duplicate", "/monitors/-3/duplicate"} {
		require.Equal(t, http.StatusBadRequest, monitorDupDo(t, r, path, "key-1").Code, path)
	}
	require.Len(t, repo.monitors, 1)
}

// AC234：源硬删除后旧 key → 409。
func TestMonitorDuplicate_DeletedSourceReturnsConflict(t *testing.T) {
	prev := service.DefaultIdempotencyCoordinator()
	service.SetDefaultIdempotencyCoordinator(nil)
	t.Cleanup(func() { service.SetDefaultIdempotencyCoordinator(prev) })

	repo := newMonitorDupRepo()
	r := monitorDupRouter(t, repo)
	require.Equal(t, http.StatusOK, monitorDupDo(t, r, "/monitors/1/duplicate", "key-1").Code)

	delete(repo.monitors, int64(1))
	w := monitorDupDo(t, r, "/monitors/1/duplicate", "key-1")
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "CHANNEL_MONITOR_DUPLICATE_SOURCE_DELETED")
}

// AC234：已提交副本在协调器回放之前就被认领，返回同一副本并打重放标记。
// 这样即使幂等存储不可用（或缓存里躺着已删除副本的旧响应），也不会重复建副本。
func TestMonitorDuplicate_StoreUnavailableRecoversCommittedCopy(t *testing.T) {
	prev := service.DefaultIdempotencyCoordinator()
	repo := newMonitorDupRepo()
	r := monitorDupRouter(t, repo)
	service.SetDefaultIdempotencyCoordinator(nil)

	require.Equal(t, http.StatusOK, monitorDupDo(t, r, "/monitors/1/duplicate", "key-1").Code)
	require.Len(t, repo.monitors, 2)

	dupInstallCoordinator(t, dupStoreDownRepo{})
	t.Cleanup(func() { service.SetDefaultIdempotencyCoordinator(prev) })

	w := monitorDupDo(t, r, "/monitors/1/duplicate", "key-1")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, "true", w.Header().Get("X-Idempotency-Replayed"))
	require.Len(t, repo.monitors, 2, "replay must not create another copy")
}

// 重放同一 key 的第二次请求返回同一副本并打 X-Idempotency-Replayed 由协调器负责；
// 这里验证在没有协调器时 service 层仍按 operation 记录返回同一 ID。
func TestMonitorDuplicate_SecondCallReturnsSameCopy(t *testing.T) {
	prev := service.DefaultIdempotencyCoordinator()
	service.SetDefaultIdempotencyCoordinator(nil)
	t.Cleanup(func() { service.SetDefaultIdempotencyCoordinator(prev) })

	repo := newMonitorDupRepo()
	r := monitorDupRouter(t, repo)
	first := monitorDupDo(t, r, "/monitors/1/duplicate", "key-1")
	second := monitorDupDo(t, r, "/monitors/1/duplicate", "key-1")
	require.Equal(t, http.StatusOK, first.Code)
	require.Equal(t, http.StatusOK, second.Code)
	require.Equal(t, first.Body.String(), second.Body.String())
	require.Len(t, repo.monitors, 2)
}

// AC234：幂等存储不可用且没有已提交副本 → 原样返回 503，不建副本。
func TestMonitorDuplicate_StoreUnavailableWithoutCopyReturns503(t *testing.T) {
	dupInstallCoordinator(t, dupStoreDownRepo{})

	repo := newMonitorDupRepo()
	r := monitorDupRouter(t, repo)

	w := monitorDupDo(t, r, "/monitors/1/duplicate", "fresh-key")
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
	require.Empty(t, w.Header().Get("X-Idempotency-Recovered"))
	require.Len(t, repo.monitors, 1, "no copy may be persisted when the store is unavailable")
}

// AC234：副本被硬删除后，即使幂等协调器里还留着成功记录，也必须立刻 409。
func TestMonitorDuplicate_DeletedCopyConflictsBeforeReplay(t *testing.T) {
	prev := service.DefaultIdempotencyCoordinator()
	service.SetDefaultIdempotencyCoordinator(nil)
	t.Cleanup(func() { service.SetDefaultIdempotencyCoordinator(prev) })

	repo := newMonitorDupRepo()
	r := monitorDupRouter(t, repo)
	first := monitorDupDo(t, r, "/monitors/1/duplicate", "key-1")
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())

	var copyID int64
	for id := range repo.monitors {
		if id != 1 {
			copyID = id
		}
	}
	delete(repo.monitors, copyID)

	w := monitorDupDo(t, r, "/monitors/1/duplicate", "key-1")
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "CHANNEL_MONITOR_DUPLICATE_COPY_DELETED")
}
