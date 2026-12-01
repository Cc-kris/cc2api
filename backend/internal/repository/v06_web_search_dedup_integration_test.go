//go:build integration

package repository

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// TestV06WebSearchQuoteDedupSQL drives the production OpenAIGatewayService.RecordUsage
// with WebSearchCalls=1 and a pinned AlphaSearchQuote, settling through the real
// usageBillingRepository.Apply and Postgres dedup table. It is deliberately free of
// auth and provider flow: no HTTP, no upstream, no token handling.
func TestV06WebSearchQuoteDedupSQL(t *testing.T) {
	ctx := context.Background()
	client, db := isolatedSuiteDB(t)
	cfg := &config.Config{}

	group := mustCreateGroup(t, client, &service.Group{
		Name:           "v06-ws-" + uuid.NewString(),
		Platform:       service.PlatformOpenAI,
		RateMultiplier: 1,
	})
	user := mustCreateUser(t, client, &service.User{
		Email:        fmt.Sprintf("v06-ws-%d@example.com", time.Now().UnixNano()),
		PasswordHash: "hash",
		Balance:      100,
	})
	apiKey := mustCreateApiKey(t, client, &service.APIKey{
		UserID:  user.ID,
		GroupID: &group.ID,
		Key:     "sk-v06-ws-" + uuid.NewString(),
		Name:    "v06-ws",
	})
	apiKey.Group = group
	account := mustCreateAccount(t, client, &service.Account{
		Name:     "v06-alpha-search-" + uuid.NewString(),
		Platform: service.PlatformOpenAI,
		Type:     service.AccountTypeAPIKey,
	})

	// Only the repositories used by the alpha-quote and settlement path are real.
	// Every other optional dependency is nil by design.
	svc := service.NewOpenAIGatewayService(
		nil,
		NewUsageLogRepository(client, db),
		NewUsageBillingRepository(client, db),
		NewUserRepository(client, db),
		NewUserSubscriptionRepository(client),
		NewUserGroupRateRepository(db),
		nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil),
		nil, nil, nil,
		&service.DeferredService{}, // ScheduleLastUsedUpdate only queues in memory.
		nil, nil, nil, nil, nil, nil, nil,
	)

	quote, err := svc.QuoteAlphaSearch(ctx, apiKey, user.ID)
	require.NoError(t, err)
	charge := quote.Charge()
	require.InDelta(t, 0.01, charge, 1e-12)

	newInput := func(requestID string) *service.OpenAIRecordUsageInput {
		return &service.OpenAIRecordUsageInput{
			Result: &service.OpenAIForwardResult{
				RequestID:      requestID,
				Model:          "gpt-5.1",
				WebSearchCalls: 1,
			},
			APIKey:           apiKey,
			User:             user,
			Account:          account,
			AlphaSearchQuote: quote,
		}
	}
	readBalance := func() float64 {
		var balance float64
		require.NoError(t, db.QueryRowContext(ctx,
			"SELECT balance FROM users WHERE id = $1", user.ID).Scan(&balance))
		return balance
	}
	dedupRows := func(requestID string) int {
		var n int
		require.NoError(t, db.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM usage_billing_dedup WHERE request_id = $1 AND api_key_id = $2",
			requestID, apiKey.ID).Scan(&n))
		return n
	}

	// Same request ID twice: the second call must not debit again.
	dupID := uuid.NewString()
	require.NoError(t, svc.RecordUsage(ctx, newInput(dupID)))
	require.InDelta(t, 100-charge, readBalance(), 1e-9)
	require.NoError(t, svc.RecordUsage(ctx, newInput(dupID)))
	require.InDelta(t, 100-charge, readBalance(), 1e-9)
	require.Equal(t, 1, dedupRows(dupID))

	// Control: a distinct request ID debits exactly one more quote.
	ctrlID := uuid.NewString()
	require.NoError(t, svc.RecordUsage(ctx, newInput(ctrlID)))
	require.InDelta(t, 100-2*charge, readBalance(), 1e-9)
	require.Equal(t, 1, dedupRows(ctrlID))
}
