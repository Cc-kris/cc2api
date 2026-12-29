//go:build unit

package service

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

// V06-T33 AC95/R07/R15/R17：服务端生成或绑定的 forced billing event ID
// 必须优先于 client/local context，避免重复 client ID 合并独立扣款。
func TestResolveUsageBillingRequestID_ForcedUpstreamBeatsClientID(t *testing.T) {
	t.Parallel()
	ctx := context.WithValue(context.Background(), ctxkey.ClientRequestID, "shared-client-id")
	for _, forced := range []string{
		"web_search:uuid-1",
		"grok-video:task-1",
		"grok_audio:call-1",
		"grok_realtime:conn-1",
	} {
		require.Equal(t, forced, resolveUsageBillingRequestID(ctx, forced))
	}
}

// V06-T33 AC95：入口处绑定的 forced ID（同一次结算）必须稳定且优先于客户端 ID。
func TestResolveUsageBillingRequestID_BoundForcedIDBeatsClientIDAndIsStable(t *testing.T) {
	t.Parallel()
	ctx := context.WithValue(context.Background(), ctxkey.ClientRequestID, "shared-client-id")
	ctx = context.WithValue(ctx, ctxkey.ForcedBillingRequestID, "web_search:bound-1")
	require.Equal(t, "web_search:bound-1", resolveUsageBillingRequestID(ctx, "resp_upstream"))
	require.Equal(t, "web_search:bound-1", resolveUsageBillingRequestID(ctx, "resp_upstream"), "billing retry must reuse the same event ID")
	require.Equal(t, "web_search:bound-1", resolveUsageBillingRequestID(ctx, ""), "failover attempts must keep the bound event ID")
}

// V06-T33 AC95：普通 upstream ID 保持旧优先级 —— client/local 仍压过普通上游 ID。
func TestResolveUsageBillingRequestID_ClientKeepsPriorityOverPlainUpstream(t *testing.T) {
	t.Parallel()
	ctx := context.WithValue(context.Background(), ctxkey.ClientRequestID, "shared-client-id")
	require.Equal(t, "client:shared-client-id", resolveUsageBillingRequestID(ctx, "resp_abc"))

	localOnly := context.WithValue(context.Background(), ctxkey.RequestID, "local-1")
	require.Equal(t, "local:local-1", resolveUsageBillingRequestID(localOnly, "resp_abc"))
	require.Equal(t, "resp_abc", resolveUsageBillingRequestID(context.Background(), "resp_abc"))
}

// 非 forced 前缀的 context 值不得获得优先权（保持 client/local 语义）。
func TestResolveUsageBillingRequestID_NonForcedBoundValueDoesNotWin(t *testing.T) {
	t.Parallel()
	ctx := context.WithValue(context.Background(), ctxkey.ClientRequestID, "shared-client-id")
	ctx = context.WithValue(ctx, ctxkey.ForcedBillingRequestID, "resp_not-a-forced-namespace")
	require.Equal(t, "client:shared-client-id", resolveUsageBillingRequestID(ctx, "resp_abc"))
}

func TestIsForcedUsageBillingRequestID(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"web_search:x", "grok-video:task-1", "grok_audio:call-1", "grok_realtime:conn-1", " web_search:trimmed "} {
		require.True(t, isForcedUsageBillingRequestID(id), id)
	}
	for _, id := range []string{"", "resp_abc", "client:abc", "local:abc", "x_search:abc"} {
		require.False(t, isForcedUsageBillingRequestID(id), id)
	}
}

func TestResolveUsageBillingRequestID_BoundsOverlongIDsDeterministically(t *testing.T) {
	t.Parallel()

	sharedPrefix := strings.Repeat("magpie-upstream-req-", 3) // 60 chars
	raw1 := sharedPrefix + "0001-extra"
	raw2 := sharedPrefix + "0002-extra"

	got1 := resolveUsageBillingRequestID(context.Background(), raw1)
	got2 := resolveUsageBillingRequestID(context.Background(), raw2)
	require.Equal(t, MaxUsageLogRequestIDRunes, utf8.RuneCountInString(got1))
	require.Equal(t, MaxUsageLogRequestIDRunes, utf8.RuneCountInString(got2))
	require.NotEqual(t, got1, got2)
	require.Equal(t, got1, resolveUsageBillingRequestID(context.Background(), raw1))

	// UsageBillingCommand.Normalize must produce the exact same bounded ID so
	// usage_billing_dedup.request_id matches usage_logs.request_id.
	cmd := &UsageBillingCommand{
		RequestID:              raw1,
		SkipIfAppliedRequestID: raw2,
	}
	cmd.Normalize()
	require.Equal(t, got1, cmd.RequestID)
	require.Equal(t, got2, cmd.SkipIfAppliedRequestID)

	// Forced grok_audio prefix survives bounding intact.
	audioID := StableGrokAudioBillingRequestID(raw1)
	require.Equal(t, MaxUsageLogRequestIDRunes, utf8.RuneCountInString(audioID))
	require.True(t, isForcedUsageBillingRequestID(audioID))
	require.Equal(t, audioID, resolveUsageBillingRequestID(context.Background(), audioID))
}

func TestUsageBillingCommand_PreservesLegacyDedupRequestIDBounds(t *testing.T) {
	t.Parallel()

	t.Run("NormalizeUsageBillingRequestID rune boundaries", func(t *testing.T) {
		normEmpty, legacyEmpty := NormalizeUsageBillingRequestID("   ")
		require.Empty(t, normEmpty)
		require.Empty(t, legacyEmpty)

		exact64 := strings.Repeat("a", 64)
		norm64, legacy64 := NormalizeUsageBillingRequestID("  " + exact64 + "  ")
		require.Equal(t, exact64, norm64)
		require.Empty(t, legacy64)

		exact65 := strings.Repeat("b", 65)
		norm65, legacy65 := NormalizeUsageBillingRequestID("  " + exact65 + "\n")
		require.Equal(t, MaxUsageLogRequestIDRunes, utf8.RuneCountInString(norm65))
		require.Equal(t, exact65, legacy65)

		exact255UTF8 := strings.Repeat("请", 255)
		norm255, legacy255 := NormalizeUsageBillingRequestID(exact255UTF8)
		require.Equal(t, MaxUsageLogRequestIDRunes, utf8.RuneCountInString(norm255))
		require.Equal(t, exact255UTF8, legacy255)

		over255 := strings.Repeat("c", 256)
		norm256, legacy256 := NormalizeUsageBillingRequestID(over255)
		require.Equal(t, MaxUsageLogRequestIDRunes, utf8.RuneCountInString(norm256))
		require.Empty(t, legacy256, "VARCHAR(255) legacy column could never store >255 runes")
	})

	t.Run("UsageBillingCommand.Normalize is idempotent and preserves legacy keys without altering fingerprint", func(t *testing.T) {
		rawReq := "client:" + strings.Repeat("legacy-req-", 7)   // 84 runes (65..255)
		rawSkip := "gcache:create:" + strings.Repeat("skip-", 14) // 84 runes (65..255)
		wantReq, wantLegacyReq := NormalizeUsageBillingRequestID(rawReq)
		wantSkip, wantLegacySkip := NormalizeUsageBillingRequestID(rawSkip)
		require.Equal(t, rawReq, wantLegacyReq)
		require.Equal(t, rawSkip, wantLegacySkip)

		cmd := &UsageBillingCommand{
			RequestID:              "  " + rawReq + "  ",
			SkipIfAppliedRequestID: "  " + rawSkip + "  ",
			APIKeyID:               7,
			UserID:                 3,
			AccountID:              9,
			BalanceCost:            1.25,
		}
		preUpgradeFingerprint := buildUsageBillingFingerprint(cmd)

		cmd.Normalize()
		require.Equal(t, wantReq, cmd.RequestID)
		require.Equal(t, rawReq, cmd.LegacyRequestID)
		require.Equal(t, wantSkip, cmd.SkipIfAppliedRequestID)
		require.Equal(t, rawSkip, cmd.LegacySkipIfAppliedRequestID)
		require.Equal(t, preUpgradeFingerprint, cmd.RequestFingerprint)

		// Second Normalize (e.g. inside UsageBillingRepository.Apply) must keep legacy keys intact.
		cmd.Normalize()
		require.Equal(t, wantReq, cmd.RequestID)
		require.Equal(t, rawReq, cmd.LegacyRequestID)
		require.Equal(t, wantSkip, cmd.SkipIfAppliedRequestID)
		require.Equal(t, rawSkip, cmd.LegacySkipIfAppliedRequestID)
		require.Equal(t, preUpgradeFingerprint, cmd.RequestFingerprint)

		// Over-255-rune raw keys drop LegacyRequestID.
		over := &UsageBillingCommand{RequestID: strings.Repeat("z", 260), SkipIfAppliedRequestID: strings.Repeat("y", 260)}
		over.Normalize()
		require.Equal(t, MaxUsageLogRequestIDRunes, utf8.RuneCountInString(over.RequestID))
		require.Empty(t, over.LegacyRequestID)
		require.Equal(t, MaxUsageLogRequestIDRunes, utf8.RuneCountInString(over.SkipIfAppliedRequestID))
		require.Empty(t, over.LegacySkipIfAppliedRequestID)
	})

	t.Run("resolveUsageBillingRequestIDPair propagates legacy key through buildUsageBillingCommand", func(t *testing.T) {
		rawClientID := strings.Repeat("client-trace-", 6) // 78 runes -> "client:..." = 85 runes
		ctx := context.WithValue(context.Background(), ctxkey.ClientRequestID, rawClientID)
		normID, legacyID := resolveUsageBillingRequestIDPair(ctx, "resp_ignored")
		require.Equal(t, MaxUsageLogRequestIDRunes, utf8.RuneCountInString(normID))
		require.Equal(t, "client:"+rawClientID, legacyID)

		cmd := buildUsageBillingCommand(normID, nil, &postUsageBillingParams{
			Cost:                   &CostBreakdown{TotalCost: 1.5, ActualCost: 1.5},
			User:                   &User{ID: 1},
			APIKey:                 &APIKey{ID: 2},
			Account:                &Account{ID: 3, Type: AccountTypeAPIKey},
			BillingLegacyRequestID: legacyID,
		})
		require.NotNil(t, cmd)
		require.Equal(t, normID, cmd.RequestID)
		require.Equal(t, "client:"+rawClientID, cmd.LegacyRequestID)
	})

	t.Run("reusing normalized UsageBillingCommand with different RequestID or SkipIfAppliedRequestID discards stale legacy keys", func(t *testing.T) {
		rawReq1 := "client:" + strings.Repeat("legacy-one-", 7)     // 84 runes
		rawSkip1 := "gcache:create:" + strings.Repeat("skip1-", 12) // 86 runes
		rawReq2 := "client:" + strings.Repeat("legacy-two-", 7)     // 84 runes
		rawSkip2 := "gcache:create:" + strings.Repeat("skip2-", 12) // 86 runes
		normReq1, legacyReq1 := NormalizeUsageBillingRequestID(rawReq1)
		normSkip1, legacySkip1 := NormalizeUsageBillingRequestID(rawSkip1)
		normReq2, legacyReq2 := NormalizeUsageBillingRequestID(rawReq2)
		normSkip2, legacySkip2 := NormalizeUsageBillingRequestID(rawSkip2)
		require.Equal(t, rawReq1, legacyReq1)
		require.Equal(t, rawSkip1, legacySkip1)
		require.Equal(t, rawReq2, legacyReq2)
		require.Equal(t, rawSkip2, legacySkip2)
		require.NotEqual(t, normReq1, normReq2)
		require.NotEqual(t, normSkip1, normSkip2)

		// Case 1: Reuse normalized command with different short IDs -> stale legacy keys must be discarded.
		cmd := &UsageBillingCommand{
			RequestID:              rawReq1,
			SkipIfAppliedRequestID: rawSkip1,
			APIKeyID:               7,
		}
		cmd.Normalize()
		require.Equal(t, normReq1, cmd.RequestID)
		require.Equal(t, rawReq1, cmd.LegacyRequestID)
		require.Equal(t, normSkip1, cmd.SkipIfAppliedRequestID)
		require.Equal(t, rawSkip1, cmd.LegacySkipIfAppliedRequestID)

		cmd.RequestID = "req-reused-short"
		cmd.SkipIfAppliedRequestID = "skip-reused-short"
		cmd.Normalize()
		require.Equal(t, "req-reused-short", cmd.RequestID)
		require.Empty(t, cmd.LegacyRequestID)
		require.Equal(t, "skip-reused-short", cmd.SkipIfAppliedRequestID)
		require.Empty(t, cmd.LegacySkipIfAppliedRequestID)

		// Case 2: Reuse normalized command with different pre-normalized 64-rune IDs -> stale legacy keys must be discarded.
		cmd2 := &UsageBillingCommand{
			RequestID:              rawReq1,
			SkipIfAppliedRequestID: rawSkip1,
			APIKeyID:               7,
		}
		cmd2.Normalize()
		cmd2.RequestID = normReq2
		cmd2.SkipIfAppliedRequestID = normSkip2
		cmd2.Normalize()
		require.Equal(t, normReq2, cmd2.RequestID)
		require.Empty(t, cmd2.LegacyRequestID)
		require.Equal(t, normSkip2, cmd2.SkipIfAppliedRequestID)
		require.Empty(t, cmd2.LegacySkipIfAppliedRequestID)

		// Case 3: Reuse normalized command with different >255-rune IDs -> stale legacy keys must be discarded.
		cmd3 := &UsageBillingCommand{
			RequestID:              rawReq1,
			SkipIfAppliedRequestID: rawSkip1,
			APIKeyID:               7,
		}
		cmd3.Normalize()
		overReq := strings.Repeat("x", 260)
		overSkip := strings.Repeat("y", 260)
		cmd3.RequestID = overReq
		cmd3.SkipIfAppliedRequestID = overSkip
		cmd3.Normalize()
		require.Equal(t, NormalizeUsageLogRequestID(overReq, MaxUsageLogRequestIDRunes), cmd3.RequestID)
		require.Empty(t, cmd3.LegacyRequestID)
		require.Equal(t, NormalizeUsageLogRequestID(overSkip, MaxUsageLogRequestIDRunes), cmd3.SkipIfAppliedRequestID)
		require.Empty(t, cmd3.LegacySkipIfAppliedRequestID)

		// Case 4: Direct pair validation retains only matching 65..255-rune legacy keys.
		gotCanonical, gotLegacy := normalizeUsageBillingKeyPair(normReq1, "  "+rawReq1+"  ")
		require.Equal(t, normReq1, gotCanonical)
		require.Equal(t, rawReq1, gotLegacy)

		gotCanonical, gotLegacy = normalizeUsageBillingKeyPair(normReq1, rawReq2)
		require.Equal(t, normReq1, gotCanonical)
		require.Empty(t, gotLegacy)

		gotCanonical, gotLegacy = normalizeUsageBillingKeyPair("short-canonical", "other-short")
		require.Equal(t, "short-canonical", gotCanonical)
		require.Empty(t, gotLegacy)

		gotCanonical, gotLegacy = normalizeUsageBillingKeyPair(normReq1, strings.Repeat("z", 256))
		require.Equal(t, normReq1, gotCanonical)
		require.Empty(t, gotLegacy)
	})
}
