package service

import (
	"context"
	"net/http"
	"testing"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

// These tests use only in-memory repositories and RFC 5737 endpoint literals.
// No usage service or provider transport is installed.
func TestMonitorAccountQuotaCapability(t *testing.T) {
	cases := []struct {
		name        string
		account     *Account
		unsupported bool
	}{
		{"nil account", nil, true},
		{"deepseek coding", &Account{Platform: PlatformDeepSeek, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": "coding"}}, true},
		{"kimi custom coding", &Account{Platform: PlatformKimi, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": "coding", "base_url": "https://relay.example/coding"}}, true},
		{"kimi default coding", &Account{Platform: PlatformKimi, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": "coding"}}, false},
		{"kimi official coding", &Account{Platform: PlatformKimi, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": "coding", "base_url": "https://api.kimi.com/coding/v1"}}, false},
		{"kimi international coding", &Account{Platform: PlatformKimi, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": "coding", "base_url": "https://api.kimi.ai/coding/v1"}}, false},
		{"kimi spoofed coding host", &Account{Platform: PlatformKimi, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": "coding", "base_url": "https://api.kimi.com.example/coding/v1"}}, true},
		{"zhipu default coding", &Account{Platform: PlatformZhipu, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": "coding"}}, false},
		{"zhipu official coding", &Account{Platform: PlatformZhipu, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": "coding", "base_url": "https://open.bigmodel.cn/api/coding/paas/v4"}}, false},
		{"zhipu international coding", &Account{Platform: PlatformZhipu, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": "coding", "base_url": "https://api.z.ai/api/coding/paas/v4"}}, false},
		{"zhipu custom coding", &Account{Platform: PlatformZhipu, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": "coding", "base_url": "https://relay.example"}}, true},
		{"zhipu payg", &Account{Platform: PlatformZhipu}, true},
		{"minimax default coding", &Account{Platform: PlatformMiniMax, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": "coding"}}, false},
		{"minimax official cn coding", &Account{Platform: PlatformMiniMax, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": "coding", "base_url": "https://api.minimaxi.com/v1"}}, false},
		{"minimax official intl coding", &Account{Platform: PlatformMiniMax, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": "coding", "base_url": "https://api.minimax.io/anthropic"}}, false},
		{"minimax custom coding", &Account{Platform: PlatformMiniMax, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": "coding", "base_url": "https://relay.example/v1"}}, true},
		{"minimax spoofed coding host", &Account{Platform: PlatformMiniMax, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": "coding", "base_url": "https://api.minimaxi.com.example/v1"}}, true},
		{"minimax payg", &Account{Platform: PlatformMiniMax, Type: AccountTypeAPIKey}, true},
		{"kimi payg", &Account{Platform: PlatformKimi}, false},
		{"deepseek payg", &Account{Platform: PlatformDeepSeek}, false},
		{"anthropic api key", &Account{Platform: PlatformAnthropic, Type: AccountTypeAPIKey}, true},
		{"anthropic oauth", &Account{Platform: PlatformAnthropic, Type: AccountTypeOAuth}, false},
		{"anthropic setup token", &Account{Platform: PlatformAnthropic, Type: AccountTypeSetupToken}, false},
		{"openai api key", &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}, true},
		{"openai oauth", &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}, false},
		{"gemini api key", &Account{Platform: PlatformGemini, Type: AccountTypeAPIKey}, false},
		{"grok", &Account{Platform: PlatformGrok}, false},
		{"antigravity", &Account{Platform: PlatformAntigravity}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := monitorAccountQuotaCapability(tc.account)
			if tc.unsupported {
				require.ErrorIs(t, err, ErrChannelMonitorAccountNotSupportable)
				require.Equal(t, http.StatusBadRequest, infraerrors.Code(err))
			} else {
				require.NoError(t, err)
			}
		})
	}
}

type modeCapabilityMonitorRepo struct {
	ChannelMonitorRepository
	monitor *ChannelMonitor
	writes  int
}

func (r *modeCapabilityMonitorRepo) GetByID(context.Context, int64) (*ChannelMonitor, error) {
	copy := *r.monitor
	return &copy, nil
}

func (r *modeCapabilityMonitorRepo) Create(_ context.Context, m *ChannelMonitor) error {
	m.ID = 1
	return r.Update(context.Background(), m)
}

func (r *modeCapabilityMonitorRepo) Update(_ context.Context, m *ChannelMonitor) error {
	copy := *m
	r.monitor = &copy
	r.writes++
	return nil
}

type modeCapabilityAccountRepo struct {
	AccountRepository
	account *Account
	loads   int
}

func (r *modeCapabilityAccountRepo) GetByID(context.Context, int64) (*Account, error) {
	r.loads++
	if r.account == nil {
		return nil, ErrAccountNotFound
	}
	copy := *r.account
	return &copy, nil
}

func modeCapabilityPtr[T any](value T) *T { return &value }

func modeCapabilityCreateParams(provider, mode string, accountID *int64) ChannelMonitorCreateParams {
	return ChannelMonitorCreateParams{
		Name: "monitor", Provider: provider, Mode: mode, AccountID: accountID,
		Endpoint: "https://192.0.2.10", APIKey: "synthetic-monitor-key", PrimaryModel: "test-model",
		IntervalSeconds: 60,
	}
}

func TestChannelMonitorCreateAccountCapabilityByMode(t *testing.T) {
	for _, provider := range []string{MonitorProviderZhipu, MonitorProviderMiniMax, MonitorProviderOpenAI, MonitorProviderAnthropic} {
		for _, mode := range []string{MonitorModeQuota, MonitorModeActive, MonitorModePassive} {
			t.Run(provider+"/"+mode, func(t *testing.T) {
				repo := &modeCapabilityMonitorRepo{}
				accounts := &modeCapabilityAccountRepo{account: &Account{ID: 7, Platform: provider, Type: AccountTypeAPIKey}}
				svc := NewChannelMonitorService(repo, importAccountsEncryptor{}, accounts)
				monitor, err := svc.Create(context.Background(), modeCapabilityCreateParams(provider, mode, modeCapabilityPtr(int64(7))))
				switch mode {
				case MonitorModeQuota:
					require.ErrorIs(t, err, ErrChannelMonitorAccountNotSupportable) // AC53
					require.Zero(t, repo.writes)
				case MonitorModeActive:
					require.NoError(t, err)
					require.Nil(t, monitor.AccountID)
					require.Nil(t, repo.monitor.AccountID)
				case MonitorModePassive:
					require.NoError(t, err)
					require.Equal(t, int64(7), *monitor.AccountID)
					require.Equal(t, int64(7), *repo.monitor.AccountID)
				}
			})
		}
	}
}

func TestChannelMonitorProviderOnlyAndModeUpdatesRevalidate(t *testing.T) {
	for _, tc := range []struct {
		name    string
		monitor ChannelMonitor
		account Account
		params  ChannelMonitorUpdateParams
		wantErr error
	}{
		{
			name:    "provider-only cannot create antigravity active", // AC54/65
			monitor: ChannelMonitor{Provider: MonitorProviderKimi, Mode: MonitorModeActive},
			params:  ChannelMonitorUpdateParams{Provider: modeCapabilityPtr(MonitorProviderAntigravity)},
			wantErr: ErrChannelMonitorProviderMode,
		},
		{
			name:    "provider and mode cannot create antigravity active",
			monitor: ChannelMonitor{Provider: MonitorProviderOpenAI, Mode: MonitorModeQuota},
			params:  ChannelMonitorUpdateParams{Provider: modeCapabilityPtr(MonitorProviderAntigravity), Mode: modeCapabilityPtr(MonitorModeActive)},
			wantErr: ErrChannelMonitorProviderMode,
		},
		{
			name:    "provider-only rechecks account platform",
			monitor: ChannelMonitor{Provider: MonitorProviderAntigravity, Mode: MonitorModeQuota, AccountID: modeCapabilityPtr(int64(7))},
			account: Account{ID: 7, Platform: PlatformAntigravity},
			params:  ChannelMonitorUpdateParams{Provider: modeCapabilityPtr(MonitorProviderOpenAI)},
			wantErr: ErrChannelMonitorAccountProviderMismatch,
		},
		{
			name:    "provider-only rechecks quota capability",
			monitor: ChannelMonitor{Provider: MonitorProviderAntigravity, Mode: MonitorModeQuota, AccountID: modeCapabilityPtr(int64(7))},
			account: Account{ID: 7, Platform: PlatformZhipu},
			params:  ChannelMonitorUpdateParams{Provider: modeCapabilityPtr(MonitorProviderZhipu)},
			wantErr: ErrChannelMonitorAccountNotSupportable,
		},
		{
			name:    "mode-only rechecks quota capability",
			monitor: ChannelMonitor{Provider: MonitorProviderZhipu, Mode: MonitorModePassive, AccountID: modeCapabilityPtr(int64(7))},
			account: Account{ID: 7, Platform: PlatformZhipu},
			params:  ChannelMonitorUpdateParams{Mode: modeCapabilityPtr(MonitorModeQuota)},
			wantErr: ErrChannelMonitorAccountNotSupportable,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &modeCapabilityMonitorRepo{monitor: &tc.monitor}
			svc := NewChannelMonitorService(repo, importAccountsEncryptor{}, &modeCapabilityAccountRepo{account: &tc.account})
			_, err := svc.Update(context.Background(), 1, tc.params)
			require.ErrorIs(t, err, tc.wantErr)
			require.Zero(t, repo.writes)
		})
	}
}

func TestChannelMonitorLegacyInvalidRowsCanBeRenamedOrDisabled(t *testing.T) {
	for _, monitor := range []ChannelMonitor{
		{Provider: MonitorProviderAntigravity, Mode: MonitorModeActive},
		{Provider: MonitorProviderZhipu, Mode: MonitorModeQuota, AccountID: modeCapabilityPtr(int64(7))},
		{Provider: MonitorProviderOpenAI, Mode: MonitorModeQuota},
	} {
		for _, action := range []string{"rename", "disable"} {
			t.Run(monitor.Provider+"/"+action, func(t *testing.T) {
				monitor.Name = "before"
				monitor.Enabled = true
				repo := &modeCapabilityMonitorRepo{monitor: &monitor}
				accounts := &modeCapabilityAccountRepo{}
				svc := NewChannelMonitorService(repo, importAccountsEncryptor{}, accounts)
				params := ChannelMonitorUpdateParams{Name: modeCapabilityPtr("after")}
				if action == "disable" {
					params = ChannelMonitorUpdateParams{Enabled: modeCapabilityPtr(false)}
				}
				_, err := svc.Update(context.Background(), 1, params)
				require.NoError(t, err) // AC55, including missing/deleted accounts
				require.Equal(t, 1, repo.writes)
				require.Zero(t, accounts.loads)
				if action == "rename" {
					require.Equal(t, "after", repo.monitor.Name)
				} else {
					require.False(t, repo.monitor.Enabled)
				}
			})
		}
	}
}

func TestChannelMonitorBoundAccountValidation(t *testing.T) {
	for _, tc := range []struct {
		name      string
		mode      string
		accountID *int64
		accounts  *modeCapabilityAccountRepo
		wantErr   error
	}{
		{"quota requires binding", MonitorModeQuota, nil, nil, ErrChannelMonitorAccountRequired},
		{"zero", MonitorModeActive, modeCapabilityPtr(int64(0)), nil, ErrChannelMonitorInvalidAccountID},
		{"negative", MonitorModePassive, modeCapabilityPtr(int64(-1)), nil, ErrChannelMonitorInvalidAccountID},
		{"missing account repository", MonitorModeQuota, modeCapabilityPtr(int64(7)), nil, ErrChannelMonitorAccountNotSupportable},
		{"deleted account", MonitorModePassive, modeCapabilityPtr(int64(7)), &modeCapabilityAccountRepo{}, ErrAccountNotFound},
		{"platform mismatch", MonitorModePassive, modeCapabilityPtr(int64(7)), &modeCapabilityAccountRepo{account: &Account{Platform: PlatformKimi}}, ErrChannelMonitorAccountProviderMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &ChannelMonitorService{}
			if tc.accounts != nil {
				svc.accountRepo = tc.accounts
			}
			_, err := svc.validateBoundAccount(context.Background(), MonitorProviderOpenAI, tc.mode, tc.accountID)
			require.ErrorIs(t, err, tc.wantErr)
		})
	}
}
