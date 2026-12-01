//go:build integration

package handler

import (
	"context"
	"net/http"
	"strconv"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIResponsesWebSocket_GrokFirstTurnHTTPFallbackSettlesBackupOncePostgres(t *testing.T) {
	const doneOnly = "data: [DONE]\n\n"
	const partial = grokWSFirstTurnPrelude + `data: {"type":"response.output_text.delta","delta":"primary content","output_index":0,"content_index":0}` + "\n\n"
	for _, tc := range []struct {
		name, primaryWire, backupWire string
		wantCalls                     []int64
		wantSuccess, wantPrimaryFrame bool
	}{
		{"backup settles once", doneOnly, "", []int64{grokWSFirstTurnPrimaryID, grokWSFirstTurnBackupID}, true, false},
		{"dual exhaustion never settles", doneOnly, grokWSFirstTurnPrelude, []int64{grokWSFirstTurnPrimaryID, grokWSFirstTurnBackupID}, false, false},
		{"partial output does not replay or settle", partial, "", []int64{grokWSFirstTurnPrimaryID}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exerciseGrokWSFirstTurnHTTPFallbackPostgres(t, tc.primaryWire, tc.backupWire, tc.wantCalls, tc.wantSuccess, tc.wantPrimaryFrame)
		})
	}
}

func exerciseGrokWSFirstTurnHTTPFallbackPostgres(t *testing.T, primaryWire, backupWire string, wantCalls []int64, wantSuccess, wantPrimaryFrame bool) {
	t.Helper()
	const initialBalance = 10.0
	// The built-in Grok 4.5 text card prices input at $2/MTok and output at $6/MTok.
	const expectedCost = 12*2e-6 + 3*6e-6
	db := openAC149BillingPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()

	var userID, groupID, apiKeyID int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO users (email,password_hash,balance) VALUES ('user@fixture.invalid','synthetic',$1) RETURNING id`, initialBalance).Scan(&userID))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups (name,platform) VALUES ('fixture-ws-first-turn','grok') RETURNING id`).Scan(&groupID))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO api_keys (key,name,user_id,group_id) VALUES ('fixture-ws-first-turn-key','fixture-ws-first-turn',$1,$2) RETURNING id`, userID, groupID).Scan(&apiKeyID))
	// Account IDs are fixed because the shared upstream fixture selects the primary wire by ID.
	for _, id := range []int64{grokWSFirstTurnPrimaryID, grokWSFirstTurnBackupID} {
		_, err := db.ExecContext(ctx, `INSERT INTO accounts (id,name,platform,type) VALUES ($1,$2,'grok','oauth')`, id, "grok-ws-first-turn-"+strconv.FormatInt(id, 10))
		require.NoError(t, err)
	}
	accounts := []service.Account{
		grokWSFirstTurnAccount(grokWSFirstTurnPrimaryID, 0, groupID),
		grokWSFirstTurnAccount(grokWSFirstTurnBackupID, 1, groupID),
	}

	cfg := &config.Config{RunMode: config.RunModeStandard}
	cfg.Default.RateMultiplier = 1
	cfg.Gateway.MaxAccountSwitches = 1
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

	client := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	users := repository.NewUserRepository(client, db)
	billingCacheSvc := service.NewBillingCacheService(nil, users, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCacheSvc.Stop)
	usageRepo := repository.NewUsageLogRepository(nil, db)
	settlement := &ac149ObservedBilling{UsageBillingRepository: repository.NewUsageBillingRepository(nil, db), t: t}

	upstream := &grokWSFirstTurnUpstream{t: t, primaryWire: primaryWire, backupWire: backupWire}
	accountRepo := &openAIWSSilentRetryAccountRepoStub{accounts: accounts}
	gatewaySvc := service.NewOpenAIGatewayServiceWithWSHTTPClient(
		accountRepo, usageRepo, settlement, users, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billingCacheSvc,
		upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
		nil,
	)
	gatewaySvc.SetGrokTokenProvider(service.NewGrokTokenProvider(accountRepo, nil))

	user, err := users.GetByID(ctx, userID)
	require.NoError(t, err)
	apiKey := &service.APIKey{
		ID:      apiKeyID,
		UserID:  userID,
		GroupID: &groupID,
		Group:   &service.Group{ID: groupID, Platform: service.PlatformGrok, Status: service.StatusActive, RateMultiplier: 1},
		User:    user,
	}
	cache := &concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	}
	h := &OpenAIGatewayHandler{
		gatewayService:      gatewaySvc,
		billingCacheService: billingCacheSvc,
		apiKeyService:       &service.APIKeyService{},
		concurrencyHelper:   NewConcurrencyHelper(service.NewConcurrencyService(cache), SSEPingFormatNone, time.Second),
	}
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: userID, Concurrency: 1})
		c.Next()
	})
	router.GET("/openai/v1/responses", h.ResponsesWebSocket)

	handlerDone := make(chan struct{})
	server := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handlerDone)
		router.ServeHTTP(w, r)
	}))
	conn := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
	defer conn.CloseNow()
	writeOpenAIWSTestPayload(t, conn, `{"type":"response.create","model":"grok-4.5","input":"fixture hello","stream":true}`)

	if wantSuccess {
		for _, eventType := range []string{"response.created", "response.completed"} {
			kind, event, err := readOpenAIWSTestMessage(t, conn)
			require.NoError(t, err)
			require.Equal(t, coderws.MessageText, kind)
			require.Equal(t, eventType, gjson.GetBytes(event, "type").String())
			require.Equal(t, "resp_backup", gjson.GetBytes(event, "response.id").String())
		}
		conn.CloseNow()
	} else {
		wantClose := coderws.StatusTryAgainLater // Scheduler has no third eligible account.
		if wantPrimaryFrame {
			wantClose = coderws.StatusInternalError
		}
		var frames []string
		for {
			kind, event, err := readOpenAIWSTestMessage(t, conn)
			if err != nil {
				require.Equal(t, wantClose, coderws.CloseStatus(err))
				break
			}
			require.Equal(t, coderws.MessageText, kind)
			frames = append(frames, gjson.GetBytes(event, "type").String())
			if frames[len(frames)-1] == "response.output_text.delta" {
				require.Equal(t, "primary content", gjson.GetBytes(event, "delta").String())
			}
		}
		if wantPrimaryFrame {
			require.Equal(t, []string{"response.created", "response.content_part.added", "response.output_text.delta"}, frames)
		} else {
			require.Empty(t, frames, "neither failed attempt may emit WS frames")
		}
	}
	waitForGrokWSFirstTurnHandler(t, handlerDone)
	require.Equal(t, wantCalls, upstream.callIDs())

	var usageRows, dedupRows int
	var balance float64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_logs WHERE api_key_id=$1`, apiKeyID).Scan(&usageRows))
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_billing_dedup WHERE api_key_id=$1`, apiKeyID).Scan(&dedupRows))
	require.NoError(t, db.QueryRowContext(ctx, `SELECT balance FROM users WHERE id=$1`, userID).Scan(&balance))
	if !wantSuccess {
		require.Zero(t, usageRows)
		require.Zero(t, dedupRows)
		require.Empty(t, settlement.applied)
		require.InDelta(t, initialBalance, balance, 1e-9, "failed turns must not debit")
		return
	}
	require.Equal(t, 1, usageRows, "exactly one usage row, from the backup only")
	require.Equal(t, 1, dedupRows)
	require.Equal(t, []bool{true}, settlement.applied, "settlement applied exactly once")

	var accountID int64
	var in, out int
	var cost float64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT account_id,input_tokens,output_tokens,actual_cost FROM usage_logs WHERE api_key_id=$1`, apiKeyID).Scan(&accountID, &in, &out, &cost))
	require.Equal(t, grokWSFirstTurnBackupID, accountID)
	require.Equal(t, 12, in)
	require.Equal(t, 3, out)
	require.InDelta(t, expectedCost, cost, 1e-9, "backup uses the built-in Grok 4.5 price")

	require.InDelta(t, initialBalance-expectedCost, balance, 1e-9, "exactly one debit of the backup cost")
}
