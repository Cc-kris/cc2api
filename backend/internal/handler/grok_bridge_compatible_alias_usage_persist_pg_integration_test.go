//go:build integration

package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// A compatible vendor/grok-4.5 alias mapped to private-alias, bridged through
// Chat in standard mode, settles only the backup account's aggregate usage.
// When neither account reports aggregate usage, the request fails closed with
// no usage row, no dedup row, and no debit.
func TestGrokBridgeCompatibleAliasUsagePersistPostgres(t *testing.T) {
	t.Run("backup aggregate usage settles once", func(t *testing.T) {
		testGrokBridgeCompatibleAliasSQLBilling(t, true)
	})
	t.Run("both accounts lack aggregates fail closed", func(t *testing.T) {
		testGrokBridgeCompatibleAliasSQLBilling(t, false)
	})
}

func testGrokBridgeCompatibleAliasSQLBilling(t *testing.T, backupHasUsage bool) {
	t.Helper()
	const clientModel, wireModel = "vendor/grok-4.5", "private-alias"
	const initialBalance = 10.0
	const expectedCost = 12*2e-6 + 3*6e-6 // grok-4.5 fallback card: $2 input, $6 output per MTok.
	db := openAC149BillingPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	var userID, groupID, apiKeyID int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO users (email,password_hash,balance) VALUES ('user@fixture.invalid','synthetic',$1) RETURNING id`, initialBalance).Scan(&userID))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups (name,platform) VALUES ('fixture','openai') RETURNING id`).Scan(&groupID))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO api_keys (key,name,user_id,group_id) VALUES ('fixture-key','fixture',$1,$2) RETURNING id`, userID, groupID).Scan(&apiKeyID))

	group := &service.Group{ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive, RateMultiplier: 1}
	accounts := make([]service.Account, 0, 2)
	ids := make([]int64, 0, 2)
	for priority, name := range []string{"primary", "backup"} {
		var accountID int64
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts (name,platform,type) VALUES ($1,'openai','apikey') RETURNING id`, name).Scan(&accountID))
		ids = append(ids, accountID)
		accounts = append(accounts, service.Account{
			ID: accountID, GroupIDs: []int64{groupID}, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Priority: priority, Concurrency: 1,
			Credentials: map[string]any{
				"api_key":       "fixture-" + strconv.FormatInt(accountID, 10),
				"base_url":      "https://" + grokBridgeUsageFailoverHost,
				"model_mapping": map[string]any{clientModel: wireModel},
			},
		})
	}

	cfg := &config.Config{RunMode: config.RunModeStandard}
	cfg.Default.RateMultiplier = 1
	cfg.Gateway.MaxAccountSwitches = 1
	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	users := repository.NewUserRepository(client, db)
	billing := service.NewBillingCacheService(nil, users, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	usage := repository.NewUsageLogRepository(nil, db)
	settlement := &ac149ObservedBilling{UsageBillingRepository: repository.NewUsageBillingRepository(nil, db), t: t}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"`+clientModel+`","stream":true,"prompt_cache_key":"`+grokBridgeUsageFailoverCache+`","messages":[{"role":"user","content":"hello"}]}`))
	c.Request.Header.Set("Content-Type", "application/json")
	user, err := users.GetByID(ctx, userID)
	require.NoError(t, err)
	apiKey := &service.APIKey{ID: apiKeyID, UserID: userID, GroupID: &group.ID, Group: group, User: user}
	c.Set(string(middleware.ContextKeyAPIKey), apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: userID})

	upstream := &grokBridgeUsageFailoverUpstream{t: t, wireModel: wireModel, request: c}
	if backupHasUsage {
		upstream.validID = ids[1]
	}
	accountRepo := &openAIWSSilentRetryAccountRepoStub{accounts: accounts}
	svc := service.NewOpenAIGatewayService(
		accountRepo, usage, settlement, users, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
	)
	h := NewOpenAIGatewayHandler(svc, service.NewConcurrencyService(nil), billing, service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, cfg)
	// No worker pool is injected, so usage recording and settlement are synchronous.
	h.ChatCompletions(c)

	require.Equal(t, ids, upstream.calls)
	body := rec.Body.String()
	require.NotContains(t, body, "detail-only-")
	var usageRows, dedupRows int
	var balance float64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_logs WHERE api_key_id=$1`, apiKeyID).Scan(&usageRows))
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_billing_dedup WHERE api_key_id=$1`, apiKeyID).Scan(&dedupRows))
	require.NoError(t, db.QueryRowContext(ctx, `SELECT balance FROM users WHERE id=$1`, userID).Scan(&balance))
	if !backupHasUsage {
		require.Equal(t, http.StatusBadGateway, rec.Code)
		require.Contains(t, body, `"code":"grok_missing_usage"`)
		require.NotContains(t, body, "data: [DONE]")
		require.Empty(t, settlement.applied)
		require.Zero(t, usageRows)
		require.Zero(t, dedupRows)
		require.Equal(t, initialBalance, balance)
		return
	}

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, 1, strings.Count(body, "success-text"))
	require.Equal(t, 1, strings.Count(body, "data: [DONE]"))
	require.Equal(t, []bool{true}, settlement.applied)
	require.Equal(t, 1, usageRows)
	require.Equal(t, 1, dedupRows)
	var accountID int64
	var in, out int
	var cost float64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT account_id,input_tokens,output_tokens,actual_cost FROM usage_logs WHERE api_key_id=$1`, apiKeyID).Scan(&accountID, &in, &out, &cost))
	require.Equal(t, ids[1], accountID)
	require.Equal(t, 12, in)
	require.Equal(t, 3, out)
	require.InDelta(t, expectedCost, cost, 1e-9)
	require.InDelta(t, initialBalance-expectedCost, balance, 1e-9)
}
