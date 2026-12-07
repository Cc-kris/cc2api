//go:build unit

package handler

import (
	"net/http/httptest"
	"testing"

	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpsKeyPrefixRedaction(t *testing.T) {
	fullKey := "sk-3f2a9c7e8b1d4a6f0123456789abcdef"
	got := keyPrefix(fullKey, maxOpsAPIKeyPrefixLen)
	require.Equal(t, "sk-3f2a9", got)
	require.Len(t, []rune(got), 8)
	require.NotEqual(t, fullKey, got)

	require.Equal(t, "abc", keyPrefix("abc", maxOpsAPIKeyPrefixLen))
	require.Equal(t, "", keyPrefix("", maxOpsAPIKeyPrefixLen))
	require.Equal(t, "", keyPrefix("   ", maxOpsAPIKeyPrefixLen))
	require.Equal(t, "sk-3f2a9", keyPrefix("  sk-3f2a9c7e  ", maxOpsAPIKeyPrefixLen))

	unicodeKey := "密钥前缀一二三四五六七八九"
	gotUnicode := keyPrefix(unicodeKey, maxOpsAPIKeyPrefixLen)
	require.Len(t, []rune(gotUnicode), 8)
}

func TestGetOpsAPIKeyFallsBackToOpsFallbackKey(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)

	require.Nil(t, getOpsAPIKey(c))

	groupID := int64(55)
	apiKey := &service.APIKey{
		ID:      100,
		Key:     "sk-fallback-secret-0123456789",
		GroupID: &groupID,
		User:    &service.User{ID: 7},
		Group:   &service.Group{ID: groupID, Platform: service.PlatformAnthropic},
	}
	middleware2.SetOpsFallbackAPIKey(c, apiKey)

	// Fallback key must not mark the request as authenticated.
	_, authed := middleware2.GetAPIKeyFromContext(c)
	require.False(t, authed)

	got := getOpsAPIKey(c)
	require.NotNil(t, got)
	require.Equal(t, int64(100), got.ID)
	require.NotNil(t, got.User)
	require.Equal(t, int64(7), got.User.ID)
	require.NotNil(t, got.Group)
	require.Equal(t, service.PlatformAnthropic, got.Group.Platform)

	entry := &service.OpsInsertErrorLogInput{}
	applyOpsAPIKeyAttribution(entry, got)
	require.NotNil(t, entry.APIKeyID)
	require.Equal(t, int64(100), *entry.APIKeyID)
	require.Equal(t, "sk-fallb", entry.APIKeyPrefix)
	require.NotContains(t, entry.APIKeyPrefix, "secret")
	require.NotNil(t, entry.UserID)
	require.Equal(t, int64(7), *entry.UserID)
	require.NotNil(t, entry.GroupID)
	require.Equal(t, groupID, *entry.GroupID)
	require.Equal(t, service.PlatformAnthropic, entry.Platform)
}

func TestGetOpsAPIKeyPrefersPrimaryContextKey(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)

	primary := &service.APIKey{ID: 1, Key: "sk-primary-1234567890"}
	fallback := &service.APIKey{ID: 2, Key: "sk-fallback-1234567890"}
	c.Set(string(middleware2.ContextKeyAPIKey), primary)
	middleware2.SetOpsFallbackAPIKey(c, fallback)

	got := getOpsAPIKey(c)
	require.NotNil(t, got)
	require.Equal(t, int64(1), got.ID)
}
