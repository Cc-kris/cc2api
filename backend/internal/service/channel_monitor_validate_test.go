package service

import (
	"context"
	"net/http"
	"testing"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

type minimaxFakeTemplateRepo struct {
	ChannelMonitorRequestTemplateRepository
	created []*ChannelMonitorRequestTemplate
}

func (r *minimaxFakeTemplateRepo) Create(_ context.Context, t *ChannelMonitorRequestTemplate) error {
	t.ID = int64(len(r.created) + 1)
	cp := *t
	r.created = append(r.created, &cp)
	return nil
}

func TestChannelMonitorValidate_MiniMaxProviderAndModes(t *testing.T) {
	t.Run("validateProvider accepts minimax and rejects foo", func(t *testing.T) {
		require.NoError(t, validateProvider(MonitorProviderMiniMax))
		require.Contains(t, ErrChannelMonitorInvalidProvider.Message, MonitorProviderMiniMax)

		err := validateProvider("foo")
		require.ErrorIs(t, err, ErrChannelMonitorInvalidProvider)
		require.Equal(t, http.StatusUnprocessableEntity, infraerrors.Code(err))
	})

	t.Run("minimax adapter and body merge deny list", func(t *testing.T) {
		adapter, apiMode, ok := providerAdapterFor(MonitorProviderMiniMax, "")
		require.True(t, ok)
		require.Equal(t, MonitorAPIModeChatCompletions, apiMode)
		require.Equal(t, providerOpenAIPath, adapter.buildPath("MiniMax-M2.7"))
		require.Equal(t, map[string]string{"Authorization": "Bearer test-key"}, adapter.buildHeaders("test-key"))

		deny := bodyMergeKeyDenyList[bodyMergeDenyKey(MonitorProviderMiniMax, MonitorAPIModeChatCompletions)]
		require.True(t, deny["model"])
		require.True(t, deny["messages"])
		require.True(t, deny["stream"])
	})

	t.Run("create minimax monitor active passive and coding quota succeed", func(t *testing.T) {
		codingAccount := &Account{
			ID:       31,
			Platform: PlatformMiniMax,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"account_mode": AccountModeCoding,
				"base_url":     "https://api.minimaxi.com/v1",
			},
		}
		for _, tc := range []struct {
			name      string
			mode      string
			accountID *int64
		}{
			{"active", MonitorModeActive, nil},
			{"passive", MonitorModePassive, modeCapabilityPtr(int64(31))},
			{"coding quota", MonitorModeQuota, modeCapabilityPtr(int64(31))},
		} {
			t.Run(tc.name, func(t *testing.T) {
				repo := &modeCapabilityMonitorRepo{}
				accounts := &modeCapabilityAccountRepo{account: codingAccount}
				svc := NewChannelMonitorService(repo, importAccountsEncryptor{}, accounts)

				monitor, err := svc.Create(context.Background(), modeCapabilityCreateParams(MonitorProviderMiniMax, tc.mode, tc.accountID))
				require.NoError(t, err)
				require.Equal(t, MonitorProviderMiniMax, monitor.Provider)
				require.Equal(t, tc.mode, monitor.Mode)
				require.Equal(t, 1, repo.writes)
			})
		}
	})

	t.Run("create minimax coding quota succeeds for international official host", func(t *testing.T) {
		intlCoding := &Account{
			ID:       32,
			Platform: PlatformMiniMax,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"account_mode": AccountModeCoding,
				"base_url":     "https://api.minimax.io/anthropic",
			},
		}
		repo := &modeCapabilityMonitorRepo{}
		svc := NewChannelMonitorService(repo, importAccountsEncryptor{}, &modeCapabilityAccountRepo{account: intlCoding})
		monitor, err := svc.Create(context.Background(), modeCapabilityCreateParams(MonitorProviderMiniMax, MonitorModeQuota, modeCapabilityPtr(int64(32))))
		require.NoError(t, err)
		require.Equal(t, MonitorProviderMiniMax, monitor.Provider)
		require.Equal(t, MonitorModeQuota, monitor.Mode)
	})

	t.Run("create minimax payg quota and custom relay coding quota are rejected", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			account *Account
		}{
			{
				name: "payg account",
				account: &Account{
					ID:          33,
					Platform:    PlatformMiniMax,
					Type:        AccountTypeAPIKey,
					Credentials: map[string]any{"account_mode": AccountModePayG},
				},
			},
			{
				name: "custom relay coding account",
				account: &Account{
					ID:       34,
					Platform: PlatformMiniMax,
					Type:     AccountTypeAPIKey,
					Credentials: map[string]any{
						"account_mode": AccountModeCoding,
						"base_url":     "https://relay.example.com/v1",
					},
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				repo := &modeCapabilityMonitorRepo{}
				svc := NewChannelMonitorService(repo, importAccountsEncryptor{}, &modeCapabilityAccountRepo{account: tc.account})
				_, err := svc.Create(context.Background(), modeCapabilityCreateParams(MonitorProviderMiniMax, MonitorModeQuota, modeCapabilityPtr(tc.account.ID)))
				require.ErrorIs(t, err, ErrChannelMonitorAccountNotSupportable)
				require.Equal(t, http.StatusBadRequest, infraerrors.Code(err))
				require.Zero(t, repo.writes)
			})
		}
	})

	t.Run("create monitor rejects foo provider with 422", func(t *testing.T) {
		repo := &modeCapabilityMonitorRepo{}
		svc := NewChannelMonitorService(repo, importAccountsEncryptor{}, &modeCapabilityAccountRepo{})
		_, err := svc.Create(context.Background(), modeCapabilityCreateParams("foo", MonitorModeActive, nil))
		require.ErrorIs(t, err, ErrChannelMonitorInvalidProvider)
		require.Equal(t, http.StatusUnprocessableEntity, infraerrors.Code(err))
		require.Zero(t, repo.writes)
	})

	t.Run("request template accepts minimax and rejects foo", func(t *testing.T) {
		tplRepo := &minimaxFakeTemplateRepo{}
		tplSvc := NewChannelMonitorRequestTemplateService(tplRepo)

		created, err := tplSvc.Create(context.Background(), ChannelMonitorRequestTemplateCreateParams{
			Name:     "MiniMax Default",
			Provider: MonitorProviderMiniMax,
		})
		require.NoError(t, err)
		require.Equal(t, MonitorProviderMiniMax, created.Provider)
		require.Len(t, tplRepo.created, 1)

		_, err = tplSvc.Create(context.Background(), ChannelMonitorRequestTemplateCreateParams{
			Name:     "Invalid Provider",
			Provider: "foo",
		})
		require.ErrorIs(t, err, ErrChannelMonitorTemplateInvalidProvider)
		require.Equal(t, http.StatusBadRequest, infraerrors.Code(err))
		require.Contains(t, ErrChannelMonitorTemplateInvalidProvider.Message, MonitorProviderMiniMax)
	})

	t.Run("monitor import spec supports minimax default endpoint and model", func(t *testing.T) {
		provider, ok := monitorProviderFromAccountPlatform(PlatformMiniMax)
		require.True(t, ok)
		require.Equal(t, MonitorProviderMiniMax, provider)
		require.Equal(t, "MiniMax-M2.7", monitorPrimaryModelForProvider(MonitorProviderMiniMax))
	})
}
