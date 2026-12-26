package repository

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/enttest"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	_ "modernc.org/sqlite"
)

func newChannelMonitorDuplicateSQLite(t *testing.T) (*channelMonitorRepository, *dbent.Client) {
	t.Helper()
	db, err := sql.Open("sqlite", fmt.Sprintf("file:channel_monitor_dup_%d?mode=memory&cache=shared&_fk=1", time.Now().UnixNano()))
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec("PRAGMA foreign_keys = ON")
	require.NoError(t, err)

	drv := entsql.OpenDB(dialect.SQLite, db)
	client := enttest.NewClient(t, enttest.WithOptions(dbent.Driver(drv)))
	t.Cleanup(func() { _ = client.Close() })
	return &channelMonitorRepository{client: client, db: db}, client
}

func duplicateFixtureMonitor() *service.ChannelMonitor {
	accountID := int64(3)
	return &service.ChannelMonitor{
		Name: "prod", Provider: service.MonitorProviderOpenAI, Mode: service.MonitorModeQuota,
		AccountID: &accountID, APIMode: service.MonitorAPIModeChatCompletions,
		Endpoint: "https://192.0.2.10", APIKey: "enc:first-nonce", PrimaryModel: "test-model",
		ExtraModels: []string{"test-model-mini"}, GroupName: "g1", Enabled: false,
		IntervalSeconds: 120, JitterSeconds: 15, CreatedBy: 5,
		ExtraHeaders: map[string]string{"X-Test": "1"},
	}
}

// AC234：副本与操作记录同一事务提交；重试同一 operation ID 不得再建一份。
func TestChannelMonitorRepo_DuplicateCopyCommitsOperationOnce(t *testing.T) {
	repo, _ := newChannelMonitorDuplicateSQLite(t)
	ctx := context.Background()

	source := duplicateFixtureMonitor()
	source.Enabled = true
	require.NoError(t, repo.Create(ctx, source))

	copied := duplicateFixtureMonitor()
	operation := &service.AdminDuplicateOperation{
		OperationID:  "op-monitor-duplicate-1",
		ResourceKind: service.AdminDuplicateOperationResourceChannelMonitor,
		Fingerprint:  "channel_monitor:1",
	}
	require.NoError(t, repo.CreateDuplicateCopy(ctx, copied, operation))
	require.NotZero(t, copied.ID)
	require.NotEqual(t, source.ID, copied.ID)

	record, err := repo.FindDuplicateOperation(ctx, operation.OperationID)
	require.NoError(t, err)
	require.NotNil(t, record)
	require.Equal(t, copied.ID, record.TargetID)

	// 同 operation ID 再写一次必须失败（主键冲突），且不留下第二份副本。
	second := duplicateFixtureMonitor()
	err = repo.CreateDuplicateCopy(ctx, second, operation)
	require.Error(t, err)

	_, total, err := repo.List(ctx, service.ChannelMonitorListParams{Page: 1, PageSize: 10})
	require.NoError(t, err)
	require.Equal(t, int64(2), total, "source + exactly one copy")

	missing, err := repo.FindDuplicateOperation(ctx, "op-never-used")
	require.NoError(t, err)
	require.Nil(t, missing)
}

// 失败的事务不得留下半份副本。
func TestChannelMonitorRepo_DuplicateRollsBackOnOperationConflict(t *testing.T) {
	repo, _ := newChannelMonitorDuplicateSQLite(t)
	ctx := context.Background()

	first := duplicateFixtureMonitor()
	op := &service.AdminDuplicateOperation{
		OperationID:  "op-taken",
		ResourceKind: service.AdminDuplicateOperationResourceChannelMonitor,
		Fingerprint:  "fp",
	}
	require.NoError(t, repo.CreateDuplicateCopy(ctx, first, op))

	// 使用已被占用的 operation ID 提交另一份副本：写操作记录失败 → 整体回滚。
	second := duplicateFixtureMonitor()
	second.Name = "prod-2"
	err := repo.CreateDuplicateCopy(ctx, second, &service.AdminDuplicateOperation{
		OperationID:  "op-taken",
		ResourceKind: service.AdminDuplicateOperationResourceChannelMonitor,
		Fingerprint:  "fp2",
	})
	require.Error(t, err)

	_, total, err := repo.List(ctx, service.ChannelMonitorListParams{Page: 1, PageSize: 10})
	require.NoError(t, err)
	require.Equal(t, int64(1), total, "rolled-back copy must not be persisted")
}
