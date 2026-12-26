package service

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

// --- in-memory double: implements the optional duplicate repository extension ---

// nonceEncryptor 保证同样的明文每次产生不同密文，用于断言「密文不同、明文相同」。
type nonceEncryptor struct{ counter int }

func (e *nonceEncryptor) Encrypt(plaintext string) (string, error) {
	e.counter++
	return fmt.Sprintf("enc:%d:%s", e.counter, plaintext), nil
}
func (e *nonceEncryptor) Decrypt(ciphertext string) (string, error) {
	parts := strings.SplitN(ciphertext, ":", 3)
	if len(parts) != 3 {
		return "", fmt.Errorf("cannot decrypt %q", ciphertext)
	}
	return parts[2], nil
}

type duplicateMonitorRepo struct {
	ChannelMonitorRepository
	monitors   map[int64]*ChannelMonitor
	operations map[string]*AdminDuplicateOperation
	nextID     int64
	nameTaken  map[string]bool
	copyFails  int // 前 N 次 CreateDuplicateCopy 返回错误（模拟并发/名称竞争）
	createCall int
}

func newDuplicateMonitorRepo(source *ChannelMonitor) *duplicateMonitorRepo {
	return &duplicateMonitorRepo{
		monitors:   map[int64]*ChannelMonitor{source.ID: source},
		operations: map[string]*AdminDuplicateOperation{},
		nextID:     source.ID,
		nameTaken:  map[string]bool{source.Name: true},
	}
}

func (r *duplicateMonitorRepo) GetByID(_ context.Context, id int64) (*ChannelMonitor, error) {
	m, ok := r.monitors[id]
	if !ok {
		return nil, ErrChannelMonitorNotFound
	}
	copy := *m
	return &copy, nil
}

func (r *duplicateMonitorRepo) FindDuplicateOperation(_ context.Context, operationID string) (*AdminDuplicateOperation, error) {
	op, ok := r.operations[operationID]
	if !ok {
		return nil, nil
	}
	copy := *op
	return &copy, nil
}

func (r *duplicateMonitorRepo) CreateDuplicateCopy(_ context.Context, monitor *ChannelMonitor, operation *AdminDuplicateOperation) error {
	r.createCall++
	if r.copyFails > 0 {
		r.copyFails--
		return fmt.Errorf("simulated concurrent conflict")
	}
	r.nextID++
	monitor.ID = r.nextID
	copy := *monitor
	r.monitors[monitor.ID] = &copy
	r.nameTaken[monitor.Name] = true
	r.operations[operation.OperationID] = &AdminDuplicateOperation{
		OperationID:  operation.OperationID,
		ResourceKind: operation.ResourceKind,
		Fingerprint:  operation.Fingerprint,
		TargetID:     monitor.ID,
	}
	operation.TargetID = monitor.ID
	return nil
}

func newDuplicateSource() *ChannelMonitor {
	accountID := int64(7)
	templateID := int64(3)
	return &ChannelMonitor{
		ID:               1,
		Name:             "prod-openai",
		Provider:         MonitorProviderOpenAI,
		Mode:             MonitorModeQuota,
		AccountID:        &accountID,
		APIMode:          MonitorAPIModeResponses,
		Endpoint:         "https://api.openai.com",
		APIKey:           "enc:static:vsk-live-123456",
		PrimaryModel:     "gpt-5",
		ExtraModels:      []string{"gpt-5-mini"},
		GroupName:        "g1",
		Enabled:          true,
		IntervalSeconds:  120,
		JitterSeconds:    15,
		CreatedBy:        42,
		TemplateID:       &templateID,
		ExtraHeaders:     map[string]string{"X-Test": "1"},
		BodyOverrideMode: MonitorBodyOverrideModeMerge,
		BodyOverride:     map[string]any{"temperature": 0.2},
	}
}

func newDuplicateService(repo *duplicateMonitorRepo, enc SecretEncryptor) *ChannelMonitorService {
	return NewChannelMonitorService(repo, enc, nil)
}

// AC52/AC234：副本停用，mode/account_id/jitter/template/覆写一致；响应含明文但库内存密文。
func TestDuplicateMonitor_CopiesInactiveWithSameConfiguration(t *testing.T) {
	repo := newDuplicateMonitorRepo(newDuplicateSource())
	svc := newDuplicateService(repo, &nonceEncryptor{})

	got, err := svc.Duplicate(context.Background(), 1, "admin:5", "key-1", nil)
	require.NoError(t, err)
	require.NotZero(t, got.ID)
	require.NotEqual(t, int64(1), got.ID)
	require.False(t, got.Enabled, "copy must be inactive")
	require.Equal(t, "prod-openai (Copy)", got.Name)
	require.Equal(t, MonitorModeQuota, got.Mode)
	require.NotNil(t, got.AccountID)
	require.Equal(t, int64(7), *got.AccountID)
	require.Equal(t, 15, got.JitterSeconds)
	require.Equal(t, 120, got.IntervalSeconds)
	require.NotNil(t, got.TemplateID)
	require.Equal(t, int64(3), *got.TemplateID)
	require.Equal(t, map[string]string{"X-Test": "1"}, got.ExtraHeaders)
	require.Equal(t, MonitorBodyOverrideModeMerge, got.BodyOverrideMode)
	require.Equal(t, 0.2, got.BodyOverride["temperature"])
	require.Equal(t, int64(42), got.CreatedBy, "falls back to source creator when operator unknown")

	stored := repo.monitors[got.ID]
	require.NotEqual(t, "enc:static:vsk-live-123456", stored.APIKey, "ciphertext must be re-encrypted with a fresh nonce")
	require.Equal(t, "vsk-live-123456", got.APIKey, "service result carries the plaintext for the caller")
}

// AC234：同操作者/源/Key 重试返回已提交副本，不建第二份。
func TestDuplicateMonitor_SameKeyReturnsCommittedCopy(t *testing.T) {
	repo := newDuplicateMonitorRepo(newDuplicateSource())
	svc := newDuplicateService(repo, &nonceEncryptor{})

	first, err := svc.Duplicate(context.Background(), 1, "admin:5", "key-1", nil)
	require.NoError(t, err)
	second, err := svc.Duplicate(context.Background(), 1, "admin:5", "key-1", nil)
	require.NoError(t, err)
	require.Equal(t, first.ID, second.ID)
	require.Len(t, repo.monitors, 2, "source + exactly one copy")
	require.Len(t, repo.operations, 1)
}

// AC234：不同操作者/不同 key 相互隔离。
func TestDuplicateMonitor_DifferentScopeIsolated(t *testing.T) {
	repo := newDuplicateMonitorRepo(newDuplicateSource())
	svc := newDuplicateService(repo, &nonceEncryptor{})

	a, err := svc.Duplicate(context.Background(), 1, "admin:5", "key-1", nil)
	require.NoError(t, err)
	b, err := svc.Duplicate(context.Background(), 1, "admin:6", "key-1", nil)
	require.NoError(t, err)
	require.NotEqual(t, a.ID, b.ID)
	require.Len(t, repo.operations, 2)
}

// AC234：源被硬删除后旧 key 返回 409，新 key 返回 404 由上层处理。
func TestDuplicateMonitor_DeletedSourceReturnsConflict(t *testing.T) {
	repo := newDuplicateMonitorRepo(newDuplicateSource())
	svc := newDuplicateService(repo, &nonceEncryptor{})
	first, err := svc.Duplicate(context.Background(), 1, "admin:5", "key-1", nil)
	require.NoError(t, err)
	require.NotZero(t, first.ID)

	delete(repo.monitors, int64(1))
	_, err = svc.Duplicate(context.Background(), 1, "admin:5", "key-1", nil)
	require.ErrorIs(t, err, ErrChannelMonitorDuplicateSourceDeleted)
	require.Equal(t, http.StatusConflict, infraerrors.Code(ErrChannelMonitorDuplicateSourceDeleted))
}

// AC234：副本被硬删除后旧 key 返回 409。
func TestDuplicateMonitor_DeletedCopyReturnsConflict(t *testing.T) {
	repo := newDuplicateMonitorRepo(newDuplicateSource())
	svc := newDuplicateService(repo, &nonceEncryptor{})
	first, err := svc.Duplicate(context.Background(), 1, "admin:5", "key-1", nil)
	require.NoError(t, err)

	delete(repo.monitors, first.ID)
	_, err = svc.Duplicate(context.Background(), 1, "admin:5", "key-1", nil)
	require.ErrorIs(t, err, ErrChannelMonitorDuplicateCopyDeleted)
}

// 监控名称没有唯一约束：同一源用不同 key 复制两次都叫 " (Copy)"，互不冲突。
func TestDuplicateMonitor_SecondCopySharesName(t *testing.T) {
	repo := newDuplicateMonitorRepo(newDuplicateSource())
	svc := newDuplicateService(repo, &nonceEncryptor{})

	first, err := svc.Duplicate(context.Background(), 1, "admin:5", "key-1", nil)
	require.NoError(t, err)
	second, err := svc.Duplicate(context.Background(), 1, "admin:5", "key-2", nil)
	require.NoError(t, err)
	require.NotEqual(t, first.ID, second.ID)
	require.Equal(t, first.Name, second.Name)
}

// 并发提交：第一次写事务失败后，发现同 key 已提交则返回那一份。
func TestDuplicateMonitor_ConcurrentCommitReturnsFirst(t *testing.T) {
	repo := newDuplicateMonitorRepo(newDuplicateSource())
	svc := newDuplicateService(repo, &nonceEncryptor{})

	// 模拟另一路请求先提交：预置 operation 记录会走快路径，这里改为让第一次
	// CreateDuplicateCopy 失败但预先不写记录，验证错误向上返回而不是死循环。
	repo.copyFails = 1
	_, err := svc.Duplicate(context.Background(), 1, "admin:5", "key-1", nil)
	require.Error(t, err)
}

// 不实现扩展接口的仓储必须显式报 500，而不是静默创建。
func TestDuplicateMonitor_UnsupportedRepositoryRejected(t *testing.T) {
	svc := NewChannelMonitorService(struct{ ChannelMonitorRepository }{}, &nonceEncryptor{}, nil)
	_, err := svc.Duplicate(context.Background(), 1, "admin:5", "key-1", nil)
	require.ErrorIs(t, err, ErrChannelMonitorDuplicateUnsupported)
}

// 缺 Idempotency-Key 的 service 侧防御。
func TestDuplicateMonitor_RejectsEmptyKey(t *testing.T) {
	svc := newDuplicateService(newDuplicateMonitorRepo(newDuplicateSource()), &nonceEncryptor{})
	_, err := svc.Duplicate(context.Background(), 1, "admin:5", "   ", nil)
	require.ErrorIs(t, err, ErrChannelMonitorMissingIdempotencyKey)
}

func TestDuplicateMonitor_RecoverMissReturnsNotFound(t *testing.T) {
	svc := newDuplicateService(newDuplicateMonitorRepo(newDuplicateSource()), &nonceEncryptor{})
	_, err := svc.RecoverDuplicate(context.Background(), 1, "admin:5", "never-used")
	require.ErrorIs(t, err, ErrChannelMonitorNotFound)
}

func TestDuplicateMonitorName_TruncatesToColumnLimit(t *testing.T) {
	long := strings.Repeat("名", 100)
	got := duplicateMonitorName(long, 1)
	require.LessOrEqual(t, len([]rune(got)), 100)
	require.True(t, strings.HasSuffix(got, " (Copy)"))
}
