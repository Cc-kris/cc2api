//go:build unit

package adminaccess

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestScopedPermissionCatalogRequiresExplicitGrant(t *testing.T) {
	catalog := PermissionCatalog()
	byID := make(map[string]Permission, len(catalog))
	for _, entry := range catalog {
		require.NotEmpty(t, entry.ID)
		require.NotEmpty(t, entry.Label, "empty label for %s", entry.ID)
		require.NotEmpty(t, entry.Category, "empty category for %s", entry.ID)
		require.Contains(t, []string{"global", "account", "group"}, entry.Scope, "invalid scope for %s", entry.ID)
		_, dup := byID[entry.ID]
		require.False(t, dup, "duplicate permission ID: %s", entry.ID)
		byID[entry.ID] = entry
	}

	for _, id := range []string{
		// 上游核心权限
		"accounts.identity.read", "accounts.usage.read", "accounts.options.write",
		"accounts.rate.write", "accounts.create", "accounts.refresh", "accounts.recover",
		"groups.list.read", "groups.capacity.read", "openai.tokens.refresh",
		"ops.read", "ops.errors.read",
		// CCAI 扩展全局权限
		"finance.read", "finance.write", "finance.settlements.operate", "finance.backfill", "finance.export",
		"upstreams.read", "upstreams.write", "upstreams.sync",
		"upstream_finance_protocols.read", "upstream_finance_protocols.write",
		"accounts.finance.read", "accounts.finance.write",
		"grok.read", "grok.write",
		"channel_monitors.read", "channel_monitors.write",
		"affiliates.read", "affiliates.write",
		"ops.errors.export",
		"ops.ai_analysis.read", "ops.ai_analysis.write",
		"ops.settings.read", "ops.settings.write",
		"ops.system_logs.read", "ops.system_logs.cleanup",
		"audit_logs.read",
	} {
		_, ok := byID[id]
		require.True(t, ok, "权限未登记: %s", id)
	}

	// 保持上游安全边界：禁止新增 accounts.write、backups.*、settings.*，并确认已删空的 subscriptions.restore
	for id := range byID {
		require.NotEqual(t, "accounts.write", id)
		require.NotEqual(t, "subscriptions.restore", id)
		require.False(t, strings.HasPrefix(id, "backups."), "backups.* must not be in scoped catalog: %s", id)
		require.False(t, strings.HasPrefix(id, "settings."), "settings.* must not be in scoped catalog: %s", id)
	}

	require.False(t, RouteAllowed(Policy{}, "POST", "/api/v1/admin/openai/refresh-token"), "旧策略不得继承新增权限")
}

// TestCCAIAdminAccessCatalogAllowAndDeny 覆盖 V08-AC47、V08-AC48、V08-AC49 及 audit_logs.read。
func TestCCAIAdminAccessCatalogAllowAndDeny(t *testing.T) {
	tests := []struct {
		name   string
		policy Policy
		allow  [][2]string
		deny   [][2]string
	}{
		{
			name:   "V08-AC47 finance.read",
			policy: Policy{GlobalPermissions: []string{"finance.read"}},
			allow: [][2]string{
				{"GET", "/api/v1/admin/finance/overview"},
				{"GET", "/api/v1/admin/finance/stats"},
				{"GET", "/api/v1/admin/dashboard/revenue-overview"},
				{"GET", "/api/v1/admin/dashboard/repurchase-distribution"},
				{"GET", "/api/v1/admin/usage/:id/finance"},
			},
			deny: [][2]string{
				{"POST", "/api/v1/admin/finance/exports"},
				{"PUT", "/api/v1/admin/finance/alerts/:id"},
				{"POST", "/api/v1/admin/finance/backfill/run"},
				{"GET", "/api/v1/admin/users"},
			},
		},
		{
			name:   "V08-AC48 grok.read",
			policy: Policy{GlobalPermissions: []string{"grok.read"}},
			allow: [][2]string{
				{"GET", "/api/v1/admin/grok/runtime-sanity"},
				{"GET", "/api/v1/admin/grok/oauth/capabilities"},
				{"GET", "/api/v1/admin/grok/accounts/:id/quota"},
				{"GET", "/api/v1/admin/accounts/:id/grok-media-eligibility"},
			},
			deny: [][2]string{
				{"POST", "/api/v1/admin/grok/sso-to-oauth"},
				{"PUT", "/api/v1/admin/accounts/:id/grok-media-eligibility"},
				{"GET", "/api/v1/admin/channel-monitors"},
			},
		},
		{
			name:   "V08-AC48 channel_monitors.read",
			policy: Policy{GlobalPermissions: []string{"channel_monitors.read"}},
			allow: [][2]string{
				{"GET", "/api/v1/admin/channel-monitors"},
				{"GET", "/api/v1/admin/channel-monitors/accounts"},
				{"GET", "/api/v1/admin/channels"},
				{"GET", "/api/v1/admin/channel-monitor-templates"},
			},
			deny: [][2]string{
				{"POST", "/api/v1/admin/channel-monitors"},
				{"POST", "/api/v1/admin/channel-monitors/:id/run"},
				{"POST", "/api/v1/admin/channels"},
				{"GET", "/api/v1/admin/grok/runtime-sanity"},
			},
		},
		{
			name:   "V08-AC49 ops.read",
			policy: Policy{GlobalPermissions: []string{"ops.read"}},
			allow: [][2]string{
				{"GET", "/api/v1/admin/ops/incidents/overview"},
				{"GET", "/api/v1/admin/ops/auth-cache-invalidation/health"},
				{"GET", "/api/v1/admin/ops/dashboard/overview"},
			},
			deny: [][2]string{
				{"GET", "/api/v1/admin/ops/unified-errors/export"},
				{"GET", "/api/v1/admin/ops/unified-errors"},
				{"GET", "/api/v1/admin/ops/ws/qps"},
				{"POST", "/api/v1/admin/ops/system-logs/cleanup"},
			},
		},
		{
			name:   "ops.errors.export",
			policy: Policy{GlobalPermissions: []string{"ops.errors.export"}},
			allow: [][2]string{
				{"GET", "/api/v1/admin/ops/unified-errors/export"},
			},
			deny: [][2]string{
				{"GET", "/api/v1/admin/ops/unified-errors"},
				{"GET", "/api/v1/admin/ops/incidents/overview"},
			},
		},
		{
			name:   "audit_logs.read",
			policy: Policy{GlobalPermissions: []string{"audit_logs.read"}},
			allow: [][2]string{
				{"GET", "/api/v1/admin/audit-logs"},
				{"GET", "/api/v1/admin/audit-logs/:id"},
			},
			deny: [][2]string{
				{"POST", "/api/v1/admin/audit-logs/clear"},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, ValidatePolicy(tc.policy))
			for _, r := range tc.allow {
				require.True(t, RouteAllowed(tc.policy, r[0], r[1]), "expected allow: %s %s", r[0], r[1])
			}
			for _, r := range tc.deny {
				require.False(t, RouteAllowed(tc.policy, r[0], r[1]), "expected deny: %s %s", r[0], r[1])
			}
		})
	}
}

// TestAccountScopedExtendedRoutesPreserveIsolation 验证 V06/V07 账号扩展路由保持 scope=account 隔离模型。
func TestAccountScopedExtendedRoutesPreserveIsolation(t *testing.T) {
	tests := []struct {
		perm  string
		allow [][2]string
		deny  [][2]string
	}{
		{
			perm: "accounts.create",
			allow: [][2]string{
				{"POST", "/api/v1/admin/openai/create-from-codex-pat"},
				{"POST", "/api/v1/admin/accounts/:id/shadow"},
				{"POST", "/api/v1/admin/accounts/import/codex-session"},
			},
			deny: [][2]string{
				{"POST", "/api/v1/admin/openai/generate-auth-url"},
				{"POST", "/api/v1/admin/openai/exchange-code"},
				{"POST", "/api/v1/admin/openai/create-from-oauth"},
				{"POST", "/api/v1/admin/accounts/:id/recover-state"},
			},
		},
		{
			perm: "accounts.usage.read",
			allow: [][2]string{
				{"GET", "/api/v1/admin/accounts/:id/claude/reset-credits"},
			},
			deny: [][2]string{
				{"POST", "/api/v1/admin/accounts/:id/claude/reset-credits/redeem"},
			},
		},
		{
			perm: "accounts.refresh",
			allow: [][2]string{
				{"POST", "/api/v1/admin/openai/accounts/:id/refresh"},
			},
			deny: [][2]string{
				{"POST", "/api/v1/admin/openai/refresh-token"},
			},
		},
		{
			perm: "accounts.recover",
			allow: [][2]string{
				{"POST", "/api/v1/admin/accounts/:id/recover-state"},
				{"POST", "/api/v1/admin/accounts/:id/claude/reset-credits/redeem"},
			},
			deny: [][2]string{
				{"GET", "/api/v1/admin/accounts/:id/claude/reset-credits"},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.perm, func(t *testing.T) {
			// scope=account 权限不能放到 GlobalPermissions 中
			require.Error(t, ValidatePolicy(Policy{GlobalPermissions: []string{tc.perm}}))

			p := Policy{Rules: []Rule{{
				Permissions:  []string{tc.perm},
				GroupIDs:     []int64{1},
				AccountTypes: []string{"oauth"},
				Platforms:    []string{"openai"},
			}}}
			require.NoError(t, ValidatePolicy(p))
			for _, r := range tc.allow {
				require.True(t, RouteAllowed(p, r[0], r[1]), "expected allow: %s %s", r[0], r[1])
				require.False(t, RouteAllowed(Policy{}, r[0], r[1]), "empty policy must deny: %s %s", r[0], r[1])
			}
			for _, r := range tc.deny {
				require.False(t, RouteAllowed(p, r[0], r[1]), "expected deny: %s %s", r[0], r[1])
			}
			// 跨平台隔离依然有效（V08-AC57）
			require.True(t, p.AllowsAccount(tc.perm, Account{GroupIDs: []int64{1}, Type: "oauth", Platform: "openai"}))
			require.False(t, p.AllowsAccount(tc.perm, Account{GroupIDs: []int64{1}, Type: "oauth", Platform: "anthropic"}))
		})
	}
}
