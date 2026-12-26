package repository

import (
	"database/sql"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestValidateLockedOpenAIBulkConfig(t *testing.T) {
	apiKey := service.AccountBulkUpdateTarget{ID: 1, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey}
	oauth := service.AccountBulkUpdateTarget{ID: 2, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth}

	t.Run("accepts the supported capability set", func(t *testing.T) {
		clearIDs, err := validateLockedOpenAIBulkConfig(
			[]service.AccountBulkUpdateTarget{apiKey}, nil,
			service.AccountBulkUpdate{Credentials: map[string]any{"openai_capabilities": []any{"chat_completions", "embeddings"}}},
		)
		require.NoError(t, err)
		require.Empty(t, clearIDs)
	})

	t.Run("rejects unsupported capabilities", func(t *testing.T) {
		_, err := validateLockedOpenAIBulkConfig(
			[]service.AccountBulkUpdateTarget{apiKey}, nil,
			service.AccountBulkUpdate{Credentials: map[string]any{"openai_capabilities": []any{"chat_completions", "images"}}},
		)
		require.ErrorIs(t, err, service.ErrBulkOpenAICapabilitiesInvalid)
	})

	t.Run("rejects forced Responses without chat in the merged state", func(t *testing.T) {
		_, err := validateLockedOpenAIBulkConfig(
			[]service.AccountBulkUpdateTarget{apiKey},
			map[int64]lockedBulkAccountConfig{1: {Credentials: map[string]any{"openai_capabilities": []any{"embeddings"}}}},
			service.AccountBulkUpdate{Extra: map[string]any{"openai_responses_mode": "force_responses"}},
		)
		require.ErrorIs(t, err, service.ErrBulkOpenAIResponsesRequiresChat)
	})

	t.Run("clears persisted forced routing when chat is removed", func(t *testing.T) {
		clearIDs, err := validateLockedOpenAIBulkConfig(
			[]service.AccountBulkUpdateTarget{apiKey},
			map[int64]lockedBulkAccountConfig{
				1: {
					Credentials: map[string]any{"openai_capabilities": []any{"chat_completions", "embeddings"}},
					Extra:       map[string]any{"openai_responses_mode": "force_responses"},
				},
			},
			service.AccountBulkUpdate{Credentials: map[string]any{"openai_capabilities": []any{"embeddings"}}},
		)
		require.NoError(t, err)
		require.Equal(t, []int64{1}, clearIDs)
	})

	t.Run("rejects OpenAI capability patch for other platforms", func(t *testing.T) {
		target := service.AccountBulkUpdateTarget{ID: 3, Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey}
		_, err := validateLockedOpenAIBulkConfig(
			[]service.AccountBulkUpdateTarget{target}, nil,
			service.AccountBulkUpdate{Credentials: map[string]any{"openai_capabilities": []any{"chat_completions"}}},
		)
		require.ErrorIs(t, err, service.ErrBulkOpenAICapabilitiesInvalid)
	})

	t.Run("rejects Responses mode for OAuth accounts", func(t *testing.T) {
		_, err := validateLockedOpenAIBulkConfig(
			[]service.AccountBulkUpdateTarget{oauth}, nil,
			service.AccountBulkUpdate{Extra: map[string]any{"openai_responses_mode": "auto"}},
		)
		require.ErrorIs(t, err, service.ErrBulkOpenAIResponsesModeInvalid)
	})

	t.Run("keeps unrestricted empty capabilities compatible", func(t *testing.T) {
		hasChat, err := bulkCapabilitiesIncludeChat([]any{})
		require.NoError(t, err)
		require.True(t, hasChat)
	})

	t.Run("allows long-context only on OpenAI OAuth parent", func(t *testing.T) {
		_, err := validateLockedOpenAIBulkConfig(
			[]service.AccountBulkUpdateTarget{oauth}, nil,
			service.AccountBulkUpdate{Extra: map[string]any{"openai_long_context_billing_enabled": true}},
		)
		require.NoError(t, err)
	})

	t.Run("rejects long-context on unsupported account type", func(t *testing.T) {
		_, err := validateLockedOpenAIBulkConfig(
			[]service.AccountBulkUpdateTarget{apiKey}, nil,
			service.AccountBulkUpdate{Extra: map[string]any{"openai_long_context_billing_enabled": true}},
		)
		require.ErrorIs(t, err, service.ErrBulkOpenAILongContextInvalid)
	})

	t.Run("rejects non-boolean long-context option", func(t *testing.T) {
		_, err := validateLockedOpenAIBulkConfig(
			[]service.AccountBulkUpdateTarget{oauth}, nil,
			service.AccountBulkUpdate{Extra: map[string]any{"openai_long_context_billing_enabled": "true"}},
		)
		require.ErrorIs(t, err, service.ErrBulkOpenAILongContextInvalid)
	})

	t.Run("requires selected OAuth parent for shadow-only long-context update", func(t *testing.T) {
		parentID := int64(10)
		shadow := service.AccountBulkUpdateTarget{ID: 11, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth}
		_, err := validateLockedOpenAIBulkConfig(
			[]service.AccountBulkUpdateTarget{shadow},
			map[int64]lockedBulkAccountConfig{11: {ParentAccountID: sql.NullInt64{Int64: parentID, Valid: true}}},
			service.AccountBulkUpdate{Extra: map[string]any{"openai_long_context_billing_enabled": false}},
		)
		require.ErrorIs(t, err, service.ErrBulkOpenAIShadowParentRequired)
	})

	t.Run("allows selected parent and shadow to inherit long-context setting", func(t *testing.T) {
		parent := service.AccountBulkUpdateTarget{ID: 10, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth}
		shadow := service.AccountBulkUpdateTarget{ID: 11, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth}
		_, err := validateLockedOpenAIBulkConfig(
			[]service.AccountBulkUpdateTarget{parent, shadow},
			map[int64]lockedBulkAccountConfig{
				10: {},
				11: {ParentAccountID: sql.NullInt64{Int64: 10, Valid: true}},
			},
			service.AccountBulkUpdate{Extra: map[string]any{"openai_long_context_billing_enabled": false}},
		)
		require.NoError(t, err)
	})
}
