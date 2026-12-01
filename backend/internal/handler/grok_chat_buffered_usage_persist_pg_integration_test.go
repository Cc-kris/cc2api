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

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGrokChatBufferedUsagePersistPostgres(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name     string
		billable bool
	}{
		{name: "second account aggregate usage writes one usage_logs row", billable: true},
		{name: "both accounts detail only write no usage_logs row"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openAC149BillingPostgres(t)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			key := uuid.NewString()
			var userID, groupID, apiKeyID int64
			require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO users (email,password_hash,balance) VALUES ($1,'synthetic',10) RETURNING id`, key+"@fixture.invalid").Scan(&userID))
			require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups (name,platform) VALUES ($1,'grok') RETURNING id`, key).Scan(&groupID))
			require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO api_keys (key,name,user_id,group_id) VALUES ($1,'fixture',$2,$3) RETURNING id`, key, userID, groupID).Scan(&apiKeyID))

			group := &service.Group{ID: groupID, Platform: service.PlatformGrok, Status: service.StatusActive}
			var accounts []service.Account
			var ids []int64
			for priority, name := range []string{"first", "second"} {
				var accountID int64
				require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts (name,platform,type) VALUES ($1,'grok','oauth') RETURNING id`, name+"-"+key).Scan(&accountID))
				ids = append(ids, accountID)
				accounts = append(accounts, service.Account{
					ID: accountID, GroupIDs: []int64{groupID}, Platform: service.PlatformGrok, Type: service.AccountTypeOAuth,
					Status: service.StatusActive, Schedulable: true, Priority: priority, Concurrency: 1,
					Credentials: map[string]any{
						"access_token":  "fixture-" + strconv.FormatInt(accountID, 10),
						"refresh_token": "fixture-refresh",
						"expires_at":    time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339),
						"base_url":      "https://" + grokBufferedUsageHost,
					},
				})
			}
			validID := int64(0)
			if tc.billable {
				validID = ids[1]
			}

			cfg := &config.Config{RunMode: config.RunModeSimple}
			cfg.Default.RateMultiplier = 1
			cfg.Gateway.MaxAccountSwitches = 1
			billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(billing.Stop)
			usage := repository.NewUsageLogRepository(nil, db)
			upstream := &grokBufferedUsageUpstream{t: t, validID: validID}

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"`+grokBufferedUsageModel+`","stream":false,"messages":[{"role":"user","content":"hello"}]}`))
			c.Request.Header.Set("Content-Type", "application/json")
			apiKey := &service.APIKey{
				ID: apiKeyID, GroupID: &group.ID, Group: group, User: &service.User{ID: userID, Status: service.StatusActive},
			}
			c.Set("api_key", apiKey)
			c.Set(string(middleware.ContextKeyAPIKey), apiKey)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: userID})

			svc := service.NewOpenAIGatewayService(
				&openAIWSSilentRetryAccountRepoStub{accounts: accounts}, usage, nil, nil, nil, nil, nil, cfg, nil, nil,
				service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
			)
			svc.SetGrokTokenProvider(service.NewGrokTokenProvider(&openAIWSSilentRetryAccountRepoStub{accounts: accounts}, nil))
			h := NewOpenAIGatewayHandler(svc, service.NewConcurrencyService(nil), billing, service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, cfg)
			// No worker pool is injected; the handler waits for the usage write.
			h.ChatCompletions(c)

			require.Equal(t, ids, upstream.calls)
			require.NotContains(t, rec.Body.String(), "buffered-detail-only")
			countRows := func() int {
				var n int
				require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_logs WHERE api_key_id=$1`, apiKeyID).Scan(&n))
				return n
			}
			if !tc.billable {
				require.Equal(t, http.StatusBadGateway, rec.Code)
				require.Equal(t, "grok_missing_usage", gjson.GetBytes(rec.Body.Bytes(), "error.code").String())
				require.Zero(t, countRows())
				return
			}
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, "buffered-success", gjson.GetBytes(rec.Body.Bytes(), "choices.0.message.content").String())
			require.Equal(t, 1, countRows())
			var accountID int64
			var in, out int
			require.NoError(t, db.QueryRowContext(ctx, `SELECT account_id,input_tokens,output_tokens FROM usage_logs WHERE api_key_id=$1`, apiKeyID).Scan(&accountID, &in, &out))
			require.Equal(t, validID, accountID)
			require.Equal(t, 12, in)
			require.Equal(t, 3, out)
		})
	}
}
