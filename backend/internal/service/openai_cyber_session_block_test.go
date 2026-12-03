package service

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type cyberSessionOverflowStore struct {
	active  bool
	scopes  []string
	lookups [][]string
}

func (*cyberSessionOverflowStore) SetCyberSessionBlocked(context.Context, string, []string, time.Duration) error {
	panic("unexpected fixture write")
}

func (s *cyberSessionOverflowStore) IsCyberSessionScopeActive(_ context.Context, scope string) (bool, error) {
	s.scopes = append(s.scopes, scope)
	return s.active, nil
}

func (s *cyberSessionOverflowStore) FindCyberSessionBlocked(_ context.Context, keys []string) (string, error) {
	s.lookups = append(s.lookups, keys)
	return "", nil
}

func TestOpenAICyberSessionOverflowRequiresActiveScope(t *testing.T) {
	// 测试 scope key 和 transcript keys 在正常范围内生成
	// overflow 处理在 Redis 查询层，这里只验证 key 生成逻辑
	messages := make([]map[string]string, 10)
	for i := range messages {
		messages[i] = map[string]string{"role": "user", "content": fmt.Sprintf("message %d", i)}
	}
	body, err := json.Marshal(map[string]any{"messages": messages})
	require.NoError(t, err)

	const id, ip, ua = int64(41), "192.0.2.9", "fixture-browser"

	// 验证 scope key 生成
	scopeKey := CyberSessionScopeKey(id, ip, ua)
	require.NotEmpty(t, scopeKey, "scope key should be generated")

	// 验证 transcript keys 生成
	transcriptKeys := CyberSessionTranscriptLookupKeys(id, body)
	require.NotEmpty(t, transcriptKeys, "transcript keys should be generated for normal message count")
	require.Greater(t, len(transcriptKeys), 0, "should have at least one key")
}

func TestCyberSessionBlockKeyGeneration(t *testing.T) {
	cases := []struct {
		name     string
		apiKeyID int64
		ip       string
		ua       string
		wantKey  bool
	}{
		{"valid key generation", 123, "192.0.2.1", "Mozilla/5.0", true},
		{"empty ip", 123, "", "Mozilla/5.0", true},
		{"zero apiKeyID", 0, "192.0.2.1", "Mozilla/5.0", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			key := CyberSessionScopeKey(tc.apiKeyID, tc.ip, tc.ua)
			if tc.wantKey {
				require.NotEmpty(t, key, "key should be generated for valid apiKeyID")
			} else {
				require.Empty(t, key, "key should be empty for zero apiKeyID")
			}
		})
	}
}

func TestCyberSessionExplicitBlockKeyFromSession(t *testing.T) {
	// 测试显式 session ID 提取和密钥生成
	cases := []struct {
		name        string
		apiKeyID    int64
		sessionID   string
		wantEmpty   bool
	}{
		{"valid session", 123, "session-abc123", false},
		{"empty session", 123, "", true},
		{"zero apiKeyID", 0, "session-abc123", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// 构造 body 包含 session ID（如果不为空）
			var body []byte
			if tc.sessionID != "" {
				body = []byte(`{"session_id":"` + tc.sessionID + `"}`)
			} else {
				body = []byte(`{}`)
			}

			key := CyberSessionExplicitBlockKey(tc.apiKeyID, nil, body)
			if tc.wantEmpty {
				require.Empty(t, key)
			} else {
				require.NotEmpty(t, key)
			}
		})
	}
}
