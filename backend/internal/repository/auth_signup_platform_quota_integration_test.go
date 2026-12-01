//go:build integration

package repository

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// The signup service and quota repository are both real. Settings are local
// fixtures so the test never enables signup on another instance.
func TestV06AC06RegistrationPersistsConfiguredPlatformQuotas(t *testing.T) {
	ctx := t.Context()
	client := testEntClient(t)
	cfg := &config.Config{}
	cfg.JWT.Secret = "local-registration-fixture-not-a-shared-secret"
	cfg.JWT.ExpireHour = 1
	settings := service.NewSettingService(&invitationRaceSettingRepo{values: map[string]string{
		service.SettingKeyRegistrationEnabled:   "true",
		service.SettingKeyEmailVerifyEnabled:    "false",
		service.SettingKeyDefaultPlatformQuotas: `{"kimi":{"daily":1.25},"zhipu":{"weekly":2.5},"deepseek":{"monthly":3.75},"gemini":{}}`,
	}}, cfg)
	quotas := NewUserPlatformQuotaServiceAdapter(NewUserPlatformQuotaRepository(client))
	auth := service.NewAuthService(client, NewUserRepository(client, integrationDB), nil, nil,
		cfg, settings, nil, nil, nil, nil, nil, nil, quotas)

	email := "quota-signup-" + uuid.NewString() + "@example.test"
	t.Cleanup(func() {
		// Delete only this generated fixture; its quota and identity rows cascade.
		_, err := integrationDB.ExecContext(context.Background(), `DELETE FROM users WHERE email = $1`, email)
		require.NoError(t, err)
	})
	token, user, err := auth.Register(ctx, email, "LocalOnly-Fixture-Password!")
	require.NoError(t, err)
	require.NotNil(t, user)
	require.NotEmpty(t, token)
	require.Equal(t, email, user.Email)

	records, err := quotas.ListByUser(ctx, user.ID)
	require.NoError(t, err)
	require.Len(t, records, 3, "an unconfigured platform must not create a quota row")
	limits := make(map[string][3]*float64, len(records))
	for _, record := range records {
		limits[record.Platform] = [3]*float64{record.DailyLimitUSD, record.WeeklyLimitUSD, record.MonthlyLimitUSD}
	}
	daily, weekly, monthly := 1.25, 2.5, 3.75
	require.Equal(t, map[string][3]*float64{
		domain.PlatformKimi:     {&daily, nil, nil},
		domain.PlatformZhipu:    {nil, &weekly, nil},
		domain.PlatformDeepSeek: {nil, nil, &monthly},
	}, limits)
}
