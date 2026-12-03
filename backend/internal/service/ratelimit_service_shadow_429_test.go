package service

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestHandle429SkipsShadowAccount 锁定 Spark 影子的 429 早退:
// 影子的限流状态只能由 account_usage 的 QueryUsage 快照驱动，/responses 的
// global codex 429 头不得写回影子。网关在早退之后才接触 s.accountRepo，
// 因此零值 RateLimitService + nil repo 时一旦早退被移除就会 panic。
func TestHandle429SkipsShadowAccount(t *testing.T) {
	pid := int64(100)
	shadow := &Account{
		ID:              200,
		ParentAccountID: &pid,
		Platform:        PlatformOpenAI,
		Type:            AccountTypeOAuth,
		Status:          StatusActive,
		QuotaDimension:  QuotaDimensionSpark,
	}
	require.True(t, shadow.IsShadow())

	headers := http.Header{
		"X-Codex-Primary-Used-Percent": []string{"100"},
		"X-Codex-Primary-Reset-At":     []string{"2030-01-01T00:00:00Z"},
	}

	s := &RateLimitService{}
	require.NotPanics(t, func() {
		s.handle429(context.Background(), shadow, headers, []byte(`{"error":{"type":"usage_limit_reached"}}`))
	})
}
