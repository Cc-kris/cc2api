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
