package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIsCyberPolicyUserAllowlisted_ParseDefaults(t *testing.T) {
	cases := []struct {
		name        string
		allowlistStr string
		userID      string
		want        bool
	}{
		// 空列表 = false
		{"empty allowlist", "", "user123", false},
		{"empty allowlist any user", "", "anyone", false},

		// 单一用户
		{"single user match", "user123", "user123", true},
		{"single user no match", "user123", "other_user", false},

		// 多用户逗号分隔
		{"multiple users match first", "user1,user2,user3", "user1", true},
		{"multiple users match middle", "user1,user2,user3", "user2", true},
		{"multiple users match last", "user1,user2,user3", "user3", true},
		{"multiple users no match", "user1,user2,user3", "user4", false},

		// 空格处理
		{"users with spaces", "user1, user2 , user3", "user2", true},

		// 大小写不敏感
		{"case insensitive lowercase", "USER123", "user123", true},
		{"case insensitive uppercase", "user123", "USER123", true},
		{"case insensitive mixed", "UsEr123", "uSeR123", true},

		// 布尔字符串（虽然不是默认值，但用于兼容性）
		{"true string", "true", "true", true},
		{"false string", "false", "false", true},

		// 数字用户 ID
		{"numeric user id match", "12345,67890", "12345", true},
		{"numeric user id no match", "12345,67890", "11111", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := IsCyberPolicyUserAllowlisted(tc.allowlistStr, tc.userID)
			require.Equal(t, tc.want, result)
		})
	}
}

func TestIsCyberPolicyUserAllowlisted_EdgeCases(t *testing.T) {
	// 边界情况
	cases := []struct {
		name        string
		allowlistStr string
		userID      string
		want        bool
	}{
		// 空 userID
		{"empty user id", "user1,user2", "", false},

		// 仅空格
		{"allowlist only spaces", "   ", "user1", false},

		// 单个条目为空格
		{"entry is spaces", "user1,  ,user2", "user2", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := IsCyberPolicyUserAllowlisted(tc.allowlistStr, tc.userID)
			require.Equal(t, tc.want, result)
		})
	}
}
