//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// api_keys 的 quota_used / usage_5h|1d|7d 由计费热路径原子递增。
// 编辑 Key（改名、换分组……）若整行回写，并发累计的用量就会被旧快照覆盖。
// 这些用例锁死"只声明请求真正要改的列"。

type updateFieldsAPIKeyRepoStub struct {
	quotaBaseAPIKeyRepoStub
	key          *APIKey
	updateFields []APIKeyUpdateFields
}

// IncrementQuotaUsed 模拟计费热路径上的原子递增：只动 quota_used。
func (s *updateFieldsAPIKeyRepoStub) IncrementQuotaUsed(_ context.Context, _ int64, amount float64) (float64, error) {
	s.key.QuotaUsed += amount
	return s.key.QuotaUsed, nil
}

func (s *updateFieldsAPIKeyRepoStub) GetByID(context.Context, int64) (*APIKey, error) {
	clone := *s.key
	return &clone, nil
}

func (s *updateFieldsAPIKeyRepoStub) Update(_ context.Context, _ *APIKey, fields APIKeyUpdateFields) error {
	s.updateFields = append(s.updateFields, fields)
	return nil
}

func newUpdateFieldsAPIKeyService(key *APIKey) (*APIKeyService, *updateFieldsAPIKeyRepoStub) {
	repo := &updateFieldsAPIKeyRepoStub{key: key}
	return &APIKeyService{apiKeyRepo: repo}, repo
}

func TestAPIKeyUpdate_OnlyDeclaresRequestedColumns(t *testing.T) {
	name := "renamed"
	quota := 500.0
	rateLimit5h := 42.0
	rateLimit1d := 100.0
	rateLimit7d := 300.0
	whitelist := []string{"10.0.0.1"}
	blacklist := []string{"192.0.2.1"}

	tests := []struct {
		name string
		req  UpdateAPIKeyRequest
		want APIKeyUpdateFields
	}{
		{
			name: "name only",
			req:  UpdateAPIKeyRequest{Name: &name},
			want: APIKeyUpdateFields{Name: true},
		},
		{
			name: "quota only uses atomic reactivation guard",
			req:  UpdateAPIKeyRequest{Quota: &quota},
			want: APIKeyUpdateFields{Quota: true, AutoReactivateOnQuota: true},
		},
		{
			name: "rate limit 5h only",
			req:  UpdateAPIKeyRequest{RateLimit5h: &rateLimit5h},
			want: APIKeyUpdateFields{RateLimit5h: true},
		},
		{
			name: "rate limit 1d only",
			req:  UpdateAPIKeyRequest{RateLimit1d: &rateLimit1d},
			want: APIKeyUpdateFields{RateLimit1d: true},
		},
		{
			name: "rate limit 7d only",
			req:  UpdateAPIKeyRequest{RateLimit7d: &rateLimit7d},
			want: APIKeyUpdateFields{RateLimit7d: true},
		},
		{
			name: "ip whitelist only",
			req:  UpdateAPIKeyRequest{IPWhitelist: &whitelist},
			want: APIKeyUpdateFields{IPWhitelist: true},
		},
		{
			name: "ip blacklist only",
			req:  UpdateAPIKeyRequest{IPBlacklist: &blacklist},
			want: APIKeyUpdateFields{IPBlacklist: true},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, repo := newUpdateFieldsAPIKeyService(&APIKey{
				ID:        1,
				UserID:    7,
				Key:       "sk-test",
				Name:      "before",
				Status:    StatusActive,
				Quota:     100,
				QuotaUsed: 30,
				Usage5h:   12,
			})

			_, err := svc.Update(context.Background(), 1, 7, tt.req)
			require.NoError(t, err)
			require.Equal(t, []APIKeyUpdateFields{tt.want}, repo.updateFields)
		})
	}
}

// 显式重置仍需声明对应的列，避免收窄写入列时把功能改坏。
func TestAPIKeyUpdate_DeclaresUsageColumnsOnExplicitReset(t *testing.T) {
	reset := true
	svc, repo := newUpdateFieldsAPIKeyService(&APIKey{
		ID: 1, UserID: 7, Key: "sk-test", Status: StatusActive, Quota: 100, QuotaUsed: 30, Usage5h: 12,
	})

	_, err := svc.Update(context.Background(), 1, 7, UpdateAPIKeyRequest{
		ResetQuota:          &reset,
		ResetRateLimitUsage: &reset,
	})
	require.NoError(t, err)
	require.Equal(t, []APIKeyUpdateFields{{QuotaUsed: true, RateLimitUsage: true, AutoReactivateOnQuota: true}}, repo.updateFields)
}

// 配额扩容或置为无限制时走原子 AutoReactivateOnQuota，而非无条件覆写 Status。
func TestAPIKeyUpdate_DeclaresAtomicReactivationWithoutBlindStatusOverwrite(t *testing.T) {
	for _, quota := range []float64{500.0, 0.0, -1.0} {
		q := quota
		svc, repo := newUpdateFieldsAPIKeyService(&APIKey{
			ID: 1, UserID: 7, Key: "sk-test", Status: StatusAPIKeyQuotaExhausted, Quota: 100, QuotaUsed: 100,
		})

		_, err := svc.Update(context.Background(), 1, 7, UpdateAPIKeyRequest{Quota: &q})
		require.NoError(t, err)
		require.Equal(t, []APIKeyUpdateFields{{Quota: true, AutoReactivateOnQuota: true}}, repo.updateFields)
	}
}

// 仅修改过期时间或同时修改过期时间+配额时，未显式传 status 绝不把 fields.Status 设为 true，
// 防止旧快照绕过原子条件更新、覆盖并发的 disabled 或 quota_exhausted 状态。
func TestAPIKeyUpdate_ExpiryAndCombinedQuotaUseAtomicReactivation(t *testing.T) {
	future := time.Now().Add(24 * time.Hour)
	quota := 50.0
	explicitStatus := StatusActive

	t.Run("clear expiration only declares AutoReactivateOnExpiry without Status", func(t *testing.T) {
		svc, repo := newUpdateFieldsAPIKeyService(&APIKey{
			ID: 1, UserID: 7, Key: "sk-test", Status: StatusAPIKeyExpired, Quota: 100, QuotaUsed: 10,
		})
		updated, err := svc.Update(context.Background(), 1, 7, UpdateAPIKeyRequest{ClearExpiration: true})
		require.NoError(t, err)
		require.Equal(t, StatusActive, updated.Status)
		require.Equal(t, []APIKeyUpdateFields{{ExpiresAt: true, AutoReactivateOnExpiry: true}}, repo.updateFields)
	})

	t.Run("combined expiry and quota update declares both atomic flags without Status", func(t *testing.T) {
		past := time.Now().Add(-time.Hour)
		svc, repo := newUpdateFieldsAPIKeyService(&APIKey{
			ID: 1, UserID: 7, Key: "sk-test", Status: StatusAPIKeyExpired, Quota: 10, QuotaUsed: 12, ExpiresAt: &past,
		})
		updated, err := svc.Update(context.Background(), 1, 7, UpdateAPIKeyRequest{
			ExpiresAt: &future,
			Quota:     &quota,
		})
		require.NoError(t, err)
		require.Equal(t, StatusActive, updated.Status)
		require.Equal(t, []APIKeyUpdateFields{{
			Quota:                  true,
			ExpiresAt:              true,
			AutoReactivateOnQuota:  true,
			AutoReactivateOnExpiry: true,
		}}, repo.updateFields)
	})

	t.Run("explicit status still sets Status field directly", func(t *testing.T) {
		svc, repo := newUpdateFieldsAPIKeyService(&APIKey{
			ID: 1, UserID: 7, Key: "sk-test", Status: StatusDisabled, Quota: 10, QuotaUsed: 12,
		})
		_, err := svc.Update(context.Background(), 1, 7, UpdateAPIKeyRequest{
			Status:          &explicitStatus,
			ClearExpiration: true,
			Quota:           &quota,
		})
		require.NoError(t, err)
		require.Equal(t, []APIKeyUpdateFields{{
			Status:    true,
			Quota:     true,
			ExpiresAt: true,
		}}, repo.updateFields)
	})
}

// 计费热路径把 Key 标记为配额耗尽时只写 status，
// 否则会把刚原子递增的 quota_used 按快照覆盖掉。
func TestUpdateQuotaUsed_ExhaustedMarkOnlyDeclaresStatus(t *testing.T) {
	repo := &updateFieldsAPIKeyRepoStub{key: &APIKey{
		ID: 1, UserID: 7, Key: "sk-test", Status: StatusActive, Quota: 10, QuotaUsed: 10,
	}}
	svc := &APIKeyService{apiKeyRepo: repo}

	require.NoError(t, svc.UpdateQuotaUsed(context.Background(), 1, 5))
	require.Equal(t, []APIKeyUpdateFields{{Status: true}}, repo.updateFields)
}
