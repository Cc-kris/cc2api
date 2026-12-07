//go:build integration

package repository

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"testing"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// TestUserRepository_DeleteUser_AtomicWithAPIKeys 复现 AdminService.DeleteUser 的事务编排场景：
// 把"tombstone 软删 API Key"(apiKeyRepo.Delete) 与"软删 User"(userRepo.Delete) 放进同一个外部事务时，
// 两者必须复用 context 中的事务，而不是自起独立事务并提前提交；
// 事务内触发器仅写入 SHA-256 鉴权失效 outbox，不留存已删明文凭据。
func TestUserRepository_DeleteUser_AtomicWithAPIKeys(t *testing.T) {
	ctx := context.Background()
	client := testEntClient(t)

	userRepo := NewUserRepository(client, integrationDB)
	apiKeyRepo := NewAPIKeyRepository(client, integrationDB)

	// 已提交的初始数据：1 个用户 + 2 个 active API Key。
	user := mustCreateUser(t, client, &service.User{})
	rawKey1 := fmt.Sprintf("sk-atomic-a-%d", user.ID)
	rawKey2 := fmt.Sprintf("sk-atomic-b-%d", user.ID)
	key1 := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, Key: rawKey1})
	key2 := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, Key: rawKey2})

	hashKey := func(raw string) string {
		sum := sha256.Sum256([]byte(raw))
		return hex.EncodeToString(sum[:])
	}
	hash1 := hashKey(rawKey1)
	hash2 := hashKey(rawKey2)

	t.Cleanup(func() {
		// testEntClient 的写入不会自动回滚，best-effort 清理避免污染共享库。
		_, _ = integrationDB.Exec(`DELETE FROM auth_cache_invalidation_outbox WHERE cache_key IN ($1, $2)`, hash1, hash2)
		_, _ = integrationDB.Exec(`DELETE FROM api_keys WHERE user_id = $1`, user.ID)
		_, _ = integrationDB.Exec(`DELETE FROM users WHERE id = $1`, user.ID)
	})

	_, err := integrationDB.ExecContext(ctx,
		`DELETE FROM auth_cache_invalidation_outbox WHERE cache_key IN ($1, $2)`, hash1, hash2)
	require.NoError(t, err)

	listParams := pagination.PaginationParams{Page: 1, PageSize: 10}

	// --- Case 1: 外层事务回滚 → 删 Key、删 User 与 outbox 写入必须一起回滚 ---
	tx, err := client.Tx(ctx)
	require.NoError(t, err, "begin outer tx")
	opCtx := dbent.NewTxContext(ctx, tx)

	require.NoError(t, apiKeyRepo.Delete(opCtx, key1.ID))
	require.NoError(t, apiKeyRepo.Delete(opCtx, key2.ID))
	require.NoError(t, userRepo.Delete(opCtx, user.ID))

	require.NoError(t, tx.Rollback(), "rollback outer tx (模拟 commit 失败/中止)")

	gotUser, err := userRepo.GetByID(ctx, user.ID)
	require.NoError(t, err, "回滚后用户必须仍然存在（未被独立事务提前删除）")
	require.Equal(t, user.ID, gotUser.ID)

	keys, _, err := apiKeyRepo.ListByUserID(ctx, user.ID, listParams, service.APIKeyListFilters{})
	require.NoError(t, err, "ListByUserID")
	require.Len(t, keys, 2, "回滚后 2 个 API Key 必须仍为 active")

	var outboxCount int
	require.NoError(t, integrationDB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM auth_cache_invalidation_outbox WHERE cache_key IN ($1, $2)`,
		hash1, hash2).Scan(&outboxCount))
	require.Zero(t, outboxCount, "回滚后不应有已提交的 outbox 记录")

	// --- Case 2: 外层事务提交 → 删 Key、删 User 与 SHA-256 outbox 一起生效 ---
	tx2, err := client.Tx(ctx)
	require.NoError(t, err, "begin outer tx #2")
	opCtx2 := dbent.NewTxContext(ctx, tx2)

	require.NoError(t, apiKeyRepo.Delete(opCtx2, key1.ID))
	require.NoError(t, apiKeyRepo.Delete(opCtx2, key2.ID))
	require.NoError(t, userRepo.Delete(opCtx2, user.ID))

	require.NoError(t, tx2.Commit(), "commit outer tx")

	_, err = userRepo.GetByID(ctx, user.ID)
	require.Error(t, err, "提交后用户应被软删除，GetByID 应返回未找到")

	keysAfter, _, err := apiKeyRepo.ListByUserID(ctx, user.ID, listParams, service.APIKeyListFilters{})
	require.NoError(t, err, "ListByUserID")
	require.Empty(t, keysAfter, "提交后 API Key 应全部被软删除")

	var storedKey1, storedKey2 string
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT key FROM api_keys WHERE id = $1`, key1.ID).Scan(&storedKey1))
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT key FROM api_keys WHERE id = $1`, key2.ID).Scan(&storedKey2))
	require.Contains(t, storedKey1, "__deleted__")
	require.Contains(t, storedKey2, "__deleted__")
	require.NotEqual(t, rawKey1, storedKey1)
	require.NotEqual(t, rawKey2, storedKey2)

	require.NoError(t, integrationDB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM auth_cache_invalidation_outbox WHERE cache_key IN ($1, $2)`,
		hash1, hash2).Scan(&outboxCount))
	require.Equal(t, 2, outboxCount, "提交后应为每个被删 Key 写入一行 SHA-256 失效 outbox")
}
