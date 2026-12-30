package service

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestV13R33_NormalizeOpenAIOAuthResponsesCompatibility_PromptTypes(t *testing.T) {
	t.Run("string prompt aliases to input and removes prompt", func(t *testing.T) {
		body := []byte(`{"model":"gpt-5.4","prompt":"hello world"}`)
		normalized, changed, err := normalizeOpenAIOAuthResponsesCompatibilityBody(body)
		require.NoError(t, err)
		require.True(t, changed)
		require.Equal(t, "hello world", gjson.GetBytes(normalized, "input").String())
		require.False(t, gjson.GetBytes(normalized, "prompt").Exists())

		var req map[string]any
		require.NoError(t, json.Unmarshal(body, &req))
		require.True(t, normalizeOpenAIOAuthResponsesCompatibilityFields(req))
		require.Equal(t, "hello world", req["input"])
		_, hasPrompt := req["prompt"]
		require.False(t, hasPrompt)
	})

	t.Run("reusable object prompt template is preserved untouched", func(t *testing.T) {
		body := []byte(`{"model":"gpt-5.4","prompt":{"id":"pmpt_abc","version":"7","variables":{"topic":"ownership"}}}`)
		normalized, changed, err := normalizeOpenAIOAuthResponsesCompatibilityBody(body)
		require.NoError(t, err)
		require.False(t, changed)
		require.JSONEq(t, string(body), string(normalized))
		require.Equal(t, "pmpt_abc", gjson.GetBytes(normalized, "prompt.id").String())
		require.Equal(t, "ownership", gjson.GetBytes(normalized, "prompt.variables.topic").String())
		require.False(t, gjson.GetBytes(normalized, "input").Exists())

		var req map[string]any
		require.NoError(t, json.Unmarshal(body, &req))
		require.False(t, normalizeOpenAIOAuthResponsesCompatibilityFields(req))
		_, hasInput := req["input"]
		require.False(t, hasInput)
		promptObj, ok := req["prompt"].(map[string]any)
		require.True(t, ok)
		require.Equal(t, "pmpt_abc", promptObj["id"])
	})

	t.Run("non-string array or numeric prompt is preserved untouched", func(t *testing.T) {
		for _, body := range []string{
			`{"model":"gpt-5.4","prompt":["one","two"]}`,
			`{"model":"gpt-5.4","prompt":42}`,
		} {
			normalized, changed, err := normalizeOpenAIOAuthResponsesCompatibilityBody([]byte(body))
			require.NoError(t, err)
			require.False(t, changed)
			require.JSONEq(t, body, string(normalized))
			require.False(t, gjson.GetBytes(normalized, "input").Exists())
			require.True(t, gjson.GetBytes(normalized, "prompt").Exists())
		}
	})
}

func TestV13R33_NormalizeOpenAIResponsesLegacyIngress_PromptTemplateAndUnknownShape(t *testing.T) {
	t.Run("preserves native reusable prompt template", func(t *testing.T) {
		body := []byte(`{"model":"gpt-5.4","prompt":{"id":"pmpt_abc","version":"7","variables":{"topic":"ownership"}}}`)

		normalized, changed, err := normalizeOpenAIResponsesLegacyIngress(body)
		require.NoError(t, err)
		require.False(t, changed)
		require.JSONEq(t, string(body), string(normalized))
		require.Equal(t, "pmpt_abc", gjson.GetBytes(normalized, "prompt.id").String())
		require.False(t, gjson.GetBytes(normalized, "input").Exists())
	})

	t.Run("preserves unknown prompt shape while dropping commands", func(t *testing.T) {
		body := []byte(`{"model":"gpt-5.4","prompt":["one","two"],"commands":[{"name":"legacy"}]}`)

		normalized, changed, err := normalizeOpenAIResponsesLegacyIngress(body)
		require.NoError(t, err)
		require.True(t, changed)
		require.Equal(t, int64(2), gjson.GetBytes(normalized, "prompt.#").Int())
		require.False(t, gjson.GetBytes(normalized, "input").Exists())
		require.False(t, gjson.GetBytes(normalized, "commands").Exists())
	})
}

type failingOwnerLookupCache struct {
	stubGatewayCache
	err error
}

func (c *failingOwnerLookupCache) GetSessionAccountID(_ context.Context, _ int64, _ string) (int64, error) {
	return 0, c.err
}

func TestV13R33_OpenAIHTTPResponseOwner_CrossUserUnownedAndLookupFailClosed(t *testing.T) {
	ctx := context.Background()
	const (
		groupID    = int64(7)
		responseID = "resp_v13_r33_owner"
		ownerUser  = int64(501)
		ownerKey   = int64(601)
		otherKey   = int64(602)
		otherUser  = int64(502)
	)

	t.Run("same user cross key allowed, different user and unowned rejected", func(t *testing.T) {
		svc := &OpenAIGatewayService{openaiWSStateStore: NewOpenAIWSStateStore(nil)}
		require.NoError(t, svc.BindOpenAIHTTPResponseOwner(ctx, groupID, responseID, ownerUser, ownerKey))

		owned, err := svc.ValidateOpenAIHTTPResponseOwner(ctx, groupID, responseID, ownerUser, otherKey)
		require.NoError(t, err)
		require.True(t, owned, "same user with another API key must be allowed")

		owned, err = svc.ValidateOpenAIHTTPResponseOwner(ctx, groupID, responseID, otherUser, ownerKey)
		require.NoError(t, err)
		require.False(t, owned, "different user must be rejected even with bound API key")

		owned, err = svc.ValidateOpenAIHTTPResponseOwner(ctx, groupID, "resp_v13_r33_unowned", ownerUser, ownerKey)
		require.NoError(t, err)
		require.False(t, owned, "unowned response ID must be rejected")

		owned, err = svc.ValidateOpenAIHTTPResponseOwner(ctx, groupID, "", ownerUser, ownerKey)
		require.NoError(t, err)
		require.False(t, owned)

		owned, err = svc.ValidateOpenAIHTTPResponseOwner(ctx, groupID, responseID, 0, ownerKey)
		require.NoError(t, err)
		require.False(t, owned)
	})

	t.Run("cache lookup error fails closed", func(t *testing.T) {
		lookupErr := errors.New("redis unavailable")
		cache := &failingOwnerLookupCache{err: lookupErr}
		svc := &OpenAIGatewayService{openaiWSStateStore: NewOpenAIWSStateStore(cache)}

		owned, err := svc.ValidateOpenAIHTTPResponseOwner(ctx, groupID, "resp_v13_r33_cache_err", ownerUser, ownerKey)
		require.ErrorIs(t, err, lookupErr)
		require.False(t, owned, "owner lookup error must fail closed")
	})
}

// V07-T37 (port of upstream #8519) superseded b2b2adcf8d's 256-entry ring
// buffer fail-closed with exact recorded-length matching so unrelated long
// histories are not falsely blocked while padded blocked transcripts still hit
// with bounded Redis lookups.
func TestV13R33_CyberTranscript_ExactLengthSupersedes256Overflow(t *testing.T) {
	settingSvc := &SettingService{settingRepo: &fakeSettingRepo{vals: map[string]string{
		"cyber_session_block_enabled":     "true",
		"cyber_session_block_ttl_seconds": "60",
	}}}
	combo := &comboCacheAndStore{}
	svc := &OpenAIGatewayService{cache: combo, settingService: settingSvc}
	ctx := context.Background()
	const apiKeyID = int64(44)
	const clientIP = "198.51.100.44"
	const userAgent = "Codex CLI 2.0.0"

	hitPrefix := []map[string]string{
		{"role": "user", "content": "setup"},
		{"role": "assistant", "content": "ready"},
		{"role": "user", "content": "blocked-turn"},
	}
	hitBody, err := json.Marshal(map[string]any{"messages": hitPrefix})
	require.NoError(t, err)
	transcripts := CyberSessionTranscriptBlocks(apiKeyID, hitBody)
	require.Len(t, transcripts, 2)

	block := CyberSessionBlock{
		APIKeyID:          apiKeyID,
		ScopeKey:          CyberSessionScopeKey(apiKeyID, clientIP, userAgent),
		Keys:              []string{transcripts[0].Key, transcripts[1].Key},
		TranscriptLengths: []int{transcripts[0].Length, transcripts[1].Length},
	}

	// Inactive scope performs zero transcript lookups even on >256 messages.
	over256 := make([]map[string]string, 0, 300)
	over256 = append(over256, hitPrefix...)
	for i := len(hitPrefix); i < 300; i++ {
		over256 = append(over256, map[string]string{"role": "user", "content": "pad-" + strconv.Itoa(i)})
	}
	paddedBody, err := json.Marshal(map[string]any{"messages": over256})
	require.NoError(t, err)
	c, _ := newCyberBlockTestCtx(nil, string(paddedBody))
	require.Empty(t, svc.FindCyberSessionBlockedForRequest(ctx, apiKeyID, c, paddedBody, clientIP, userAgent))
	require.Empty(t, combo.store.findKeys)

	// Once scope is active, padded >256 blocked transcript still matches at
	// recorded length with strictly bounded candidate count (len == 2, not 300).
	svc.MarkCyberSessionBlocked(ctx, block)
	require.Equal(t, transcripts[1].Key, svc.FindCyberSessionBlockedForRequest(ctx, apiKeyID, c, paddedBody, clientIP, userAgent))
	require.Len(t, combo.store.findKeys, 1)
	require.Len(t, combo.store.findKeys[0], 2)

	// Unrelated >256-message session under active scope is not falsely blocked.
	unrelated := make([]map[string]string, 300)
	for i := range unrelated {
		unrelated[i] = map[string]string{"role": "user", "content": "clean-" + strconv.Itoa(i)}
	}
	unrelatedBody, err := json.Marshal(map[string]any{"messages": unrelated})
	require.NoError(t, err)
	unrelatedCtx, _ := newCyberBlockTestCtx(nil, string(unrelatedBody))
	require.Empty(t, svc.FindCyberSessionBlockedForRequest(ctx, apiKeyID, unrelatedCtx, unrelatedBody, clientIP, userAgent))
}
