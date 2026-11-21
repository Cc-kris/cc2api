package repository

import (
	"context"
	"fmt"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// signupQuotaCacheRecorder 只记录 DeleteUserPlatformQuotaCache 调用；其他 BillingCache 方法未实现（嵌入 nil 接口，调用即 panic）。
type signupQuotaCacheRecorder struct {
	service.BillingCache
	deleted []string
}

func (c *signupQuotaCacheRecorder) DeleteUserPlatformQuotaCache(_ context.Context, userID int64, platform string) error {
	c.deleted = append(c.deleted, fmtUserPlatformKey(userID, platform))
	return nil
}

func fmtUserPlatformKey(userID int64, platform string) string {
	return fmt.Sprintf("%d/%s", userID, platform)
}

// 注册默认额度 BulkInsertInitial：只对有限额的记录失效缓存，无限额平台与其他用户不受影响。
func TestSignupAdapter_BulkInsertInitial_InvalidatesOnlyConfiguredRecords(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })

	mock.ExpectExec("INSERT INTO user_platform_quotas").
		WillReturnResult(sqlmock.NewResult(0, 1))

	cache := &signupQuotaCacheRecorder{}
	adapter := &userPlatformQuotaServiceAdapter{
		inner: &userPlatformQuotaRepository{client: client},
		cache: cache,
	}

	limit := 5.0
	err = adapter.BulkInsertInitial(context.Background(), []service.UserPlatformQuotaRecord{
		{UserID: 7, Platform: "openai", DailyLimitUSD: &limit},
		{UserID: 7, Platform: "gemini"}, // 三档全空：不写库，也不应失效
	})
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
	require.Equal(t, []string{fmtUserPlatformKey(7, "openai")}, cache.deleted)
}
