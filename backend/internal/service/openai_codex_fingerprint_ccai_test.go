//go:build unit

package service

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

// V07-AC21：旧键 codex_identity_mode 的兼容读取。
//
// 兼容实现在 codexFingerprintModeFromExtra：新键 codex_fingerprint_mode 优先，
// 旧键在 新键缺失/非法 时兜底；旧键 disabled 等价 off。本文件断言解析结果精确到
// 档位枚举，并验证 device 旧键在请求路径上确实按 device 档收敛。

func ccaiOldIdentityModeAccount(mode any) *Account {
	return &Account{
		ID:       421,
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Extra: map[string]any{
			oldCodexIdentityModeExtraKey: mode,
			// 迁移 287 会为 device/session/full 旧键账号回填系统管理的种子；
			// 请求路径收敛除档位外还要求种子存在，故夹具按迁移后的形态构造。
			codexFingerprintSeedExtraKey: "9d1e6a2b-3c4d-4e5f-8a9b-0c1d2e3f4a5b",
			"openai_device_id":           "device-account-421",
		},
	}
}

func TestCodexFingerprintCCAI_OldIdentityModeOnly(t *testing.T) {
	tests := []struct {
		name string
		raw  any
		want codexFingerprintMode
	}{
		{name: "旧键 device 解析为 device 档而非默认 session/full", raw: "device", want: codexFingerprintDevice},
		{name: "旧键 disabled 等价 off", raw: "disabled", want: codexFingerprintOff},
		{name: "旧键大小写与空白归一后仍生效", raw: "  DeViCe  ", want: codexFingerprintDevice},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			account := ccaiOldIdentityModeAccount(tt.raw)
			require.Equal(t, tt.want, account.GetCodexFingerprintMode())
		})
	}
}

func TestCodexFingerprintCCAI_NewKeyWinsOverOldKey(t *testing.T) {
	tests := []struct {
		name   string
		newRaw string
		oldRaw string
		want   codexFingerprintMode
	}{
		{name: "新键 session 优先于旧键 device", newRaw: "session", oldRaw: "device", want: codexFingerprintSession},
		{name: "新键 off 优先于旧键 device", newRaw: "off", oldRaw: "device", want: codexFingerprintOff},
		{name: "新键 full 优先于旧键 disabled", newRaw: "full", oldRaw: "disabled", want: codexFingerprintFull},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			extra := map[string]any{
				codexFingerprintModeExtraKey: tt.newRaw,
				oldCodexIdentityModeExtraKey: tt.oldRaw,
			}
			require.Equal(t, tt.want, codexFingerprintModeFromExtra(extra))
		})
	}
}

func TestCodexFingerprintCCAI_InvalidValueFallsBackOffWithoutPanic(t *testing.T) {
	tests := []struct {
		name  string
		extra map[string]any
		want  codexFingerprintMode
	}{
		{name: "nil extra", extra: nil, want: codexFingerprintOff},
		{name: "新键非法值回退 off", extra: map[string]any{codexFingerprintModeExtraKey: "bogus"}, want: codexFingerprintOff},
		{name: "旧键非法值回退 off", extra: map[string]any{oldCodexIdentityModeExtraKey: "bogus"}, want: codexFingerprintOff},
		{name: "新键非字符串回退 off", extra: map[string]any{codexFingerprintModeExtraKey: true}, want: codexFingerprintOff},
		{name: "新键非法时旧键兜底 device", extra: map[string]any{
			codexFingerprintModeExtraKey: "bogus",
			oldCodexIdentityModeExtraKey: "device",
		}, want: codexFingerprintDevice},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got codexFingerprintMode
			require.NotPanics(t, func() {
				got = codexFingerprintModeFromExtra(tt.extra)
			})
			require.Equal(t, tt.want, got)
		})
	}
}

// 只有旧键 device 的账号在请求路径上按 device 档收敛：仅 installation_id 被改写，
// session/thread/turn 不被收敛（device 档的上游可见形态是 1 设备 + 多会话）。
func TestCodexFingerprintCCAI_OldKeyDeviceConvergesAsDevice(t *testing.T) {
	account := ccaiOldIdentityModeAccount("device")
	require.Equal(t, codexFingerprintDevice, account.GetCodexFingerprintMode())

	ids := resolveCodexFingerprintIDsFromRequest(account, http.Header{})
	require.NotNil(t, ids)
	require.Equal(t, codexFingerprintDevice, ids.mode)
	require.Equal(t, "device-account-421", ids.installationID)
	require.Empty(t, ids.sessionID)
	require.Empty(t, ids.threadID)
	require.Empty(t, ids.turnID)

	header := make(http.Header)
	applyCodexFingerprintHeaders(header, ids)
	require.Equal(t, "device-account-421", header.Get("x-codex-installation-id"))
	require.Empty(t, header.Get("session-id"))
	require.Empty(t, header.Get("thread-id"))
}

// 旧键 disabled 等价 off：请求路径不生成任何收敛 ID，不改写出站头。
func TestCodexFingerprintCCAI_OldKeyDisabledDoesNotConverge(t *testing.T) {
	account := ccaiOldIdentityModeAccount("disabled")
	require.Equal(t, codexFingerprintOff, account.GetCodexFingerprintMode())

	require.Nil(t, resolveCodexFingerprintIDsFromRequest(account, http.Header{}))

	header := make(http.Header)
	header.Set("x-codex-installation-id", "client-install-id")
	applyCodexFingerprintHeaders(header, resolveCodexFingerprintIDsFromRequest(account, http.Header{}))
	require.Equal(t, "client-install-id", header.Get("x-codex-installation-id"))
}
