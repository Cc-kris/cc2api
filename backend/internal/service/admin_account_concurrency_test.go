package service

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/stretchr/testify/require"
)

type adminAccountConcurrencyRepo struct {
	AccountRepository
	stored Account
}

func (r *adminAccountConcurrencyRepo) Create(_ context.Context, account *Account) error {
	account.ID = 88
	r.stored = *account
	return nil
}

func (r *adminAccountConcurrencyRepo) GetByID(_ context.Context, _ int64) (*Account, error) {
	account := r.stored
	return &account, nil
}

func (r *adminAccountConcurrencyRepo) Update(_ context.Context, account *Account) error {
	r.stored = *account
	return nil
}

func TestAdminGrokOAuthConcurrencyPersistence(t *testing.T) {
	t.Setenv(xai.EnvUnsafeAllowHighConcurrency, "")
	for _, tc := range []struct {
		name, platform, accountType string
		input, want                 int
	}{
		{"zero", PlatformGrok, AccountTypeOAuth, 0, 1},
		{"negative", PlatformGrok, AccountTypeOAuth, -3, 1},
		{"explicit positive", PlatformGrok, AccountTypeOAuth, 7, 7},
		{"Grok API key unchanged", PlatformGrok, AccountTypeAPIKey, 0, 0},
		{"another platform unchanged", PlatformAnthropic, AccountTypeOAuth, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			repo := &adminAccountConcurrencyRepo{}
			svc := &adminServiceImpl{accountRepo: repo}
			created, err := svc.CreateAccount(ctx, &CreateAccountInput{
				Name: "fixture", Platform: tc.platform, Type: tc.accountType,
				Concurrency: tc.input, SkipDefaultGroupBind: true,
			})
			require.NoError(t, err)
			require.Equal(t, tc.want, created.Concurrency)
			require.Equal(t, tc.want, repo.stored.Concurrency)

			repo.stored.Concurrency = 11
			updated, err := svc.UpdateAccount(ctx, created.ID, &UpdateAccountInput{Name: "renamed"})
			require.NoError(t, err)
			require.Equal(t, 11, updated.Concurrency, "omitted concurrency must preserve its value")
			require.Equal(t, 11, repo.stored.Concurrency)

			updated, err = svc.UpdateAccount(ctx, created.ID, &UpdateAccountInput{Concurrency: &tc.input})
			require.NoError(t, err)
			require.Equal(t, tc.want, updated.Concurrency)
			require.Equal(t, tc.want, repo.stored.Concurrency)
		})
	}
}
