//go:build integration

package handler

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

func openAC149BillingPostgres(t *testing.T) *sql.DB {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	container, err := postgres.Run(ctx, "postgres:18.1-alpine3.23",
		postgres.WithDatabase("ac149_fixture"), postgres.WithUsername("fixture"),
		postgres.WithPassword("fixture"), postgres.BasicWaitStrategies())
	require.NoError(t, err)
	t.Cleanup(func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		require.NoError(t, container.Terminate(cleanupCtx))
	})
	dsn, err := container.ConnectionString(ctx, "sslmode=disable", "TimeZone=UTC")
	require.NoError(t, err)
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, repository.ApplyMigrations(ctx, db))
	return db
}

type ac149ObservedBilling struct {
	service.UsageBillingRepository
	t       *testing.T
	applied []bool
}

func (r *ac149ObservedBilling) Apply(ctx context.Context, command *service.UsageBillingCommand) (*service.UsageBillingApplyResult, error) {
	result, err := r.UsageBillingRepository.Apply(ctx, command)
	require.NoError(r.t, err)
	require.NotNil(r.t, result)
	r.applied = append(r.applied, result.Applied)
	return result, err
}

// Exercise the production handler, usage conversion and both SQL repositories.
// Authentication and provider traffic are deliberately not part of this test.
func TestGatewayHandlerResponses_AC149CommittedFailureSQLBilling(t *testing.T) {
	exerciseAC149CommittedFailureSQLBilling(t,
		"/v1/responses", `{"model":"claude-sonnet-4-6","max_output_tokens":1024,"stream":true,"input":"hello"}`,
		(*GatewayHandler).Responses, `"delta":"partial"`, "response.completed",
	)
}

func TestGatewayHandlerChat_AC149CommittedFailureSQLBilling(t *testing.T) {
	exerciseAC149CommittedFailureSQLBilling(t,
		"/v1/chat/completions", `{"model":"claude-sonnet-4-6","max_tokens":1024,"stream":true,"messages":[{"role":"user","content":"hello"}]}`,
		(*GatewayHandler).ChatCompletions, `"content":"partial"`, `"finish_reason":"stop"`,
	)
}

func TestGatewayHandlerMessages_AC149CommittedFailureSQLBilling(t *testing.T) {
	exerciseAC149CommittedFailureSQLBilling(t,
		"/v1/messages", `{"model":"claude-sonnet-4-6","max_tokens":1024,"stream":true,"messages":[{"role":"user","content":"hello"}]}`,
		(*GatewayHandler).Messages, `"text":"partial"`, "message_stop",
	)
}

func exerciseAC149CommittedFailureSQLBilling(t *testing.T, path, body string, serve func(*GatewayHandler, *gin.Context), delta, successTerminal string) {
	t.Helper()
	db := openAC149BillingPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	var userID, apiKeyID, groupID int64
	key := uuid.NewString()
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO users (email,password_hash,balance) VALUES ($1,'synthetic',10) RETURNING id`, key+"@fixture.invalid").Scan(&userID))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO groups (name,platform) VALUES ($1,'anthropic') RETURNING id`, key).Scan(&groupID))
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO api_keys (key,name,user_id,group_id) VALUES ($1,'fixture',$2,$3) RETURNING id`, key, userID, groupID).Scan(&apiKeyID))
	var accounts []*service.Account
	for _, name := range []string{"first", "fallback"} {
		var accountID int64
		require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts (name,platform,type) VALUES ($1,'anthropic','apikey') RETURNING id`, name).Scan(&accountID))
		accounts = append(accounts, newStreamBillingAccount(accountID, groupID, len(accounts)+1))
	}
	first, fallback := accounts[0], accounts[1]
	first.Credentials["base_url"] = "https://compat-sql.fixture.invalid"
	fallback.Credentials["base_url"] = "https://compat-sql.fixture.invalid"

	const amount = 0.0075
	wire := responsesContinuationAttemptSSE("msg_ac149_sql", "partial", false) +
		sseEvent("message_delta", `{"type":"message_delta","delta":{},"usage":{"output_tokens":300}}`)
	steps := map[int64][]streamBillingUpstreamStep{
		first.ID: {
			{body: wire, readErr: io.ErrUnexpectedEOF},
			{body: wire, readErr: io.ErrUnexpectedEOF},
			{body: wire + sseEvent("error", `{"type":"error","error":{"type":"overloaded_error","message":"fixture overloaded"}}`)},
		},
		fallback.ID: {{body: responsesContinuationAttemptSSE("msg_fallback", "must not replay", true)}},
	}
	billing := &ac149ObservedBilling{UsageBillingRepository: repository.NewUsageBillingRepository(nil, db), t: t}
	h := newStreamBillingHarnessWithRepositories(t, false, accounts, steps, nil, repository.NewUsageLogRepository(nil, db), billing)
	t.Cleanup(h.cleanup)
	h.group.ID = groupID
	h.apiKey.ID, h.apiKey.UserID, h.apiKey.User.ID = apiKeyID, userID, userID
	h.apiKey.GroupID = &h.group.ID
	for _, account := range accounts {
		account.AccountGroups[0].GroupID = groupID
	}

	requestID := "ac149-sql-eof-" + key
	for i, tc := range []struct{ id, code string }{
		{requestID, "stream_read_error"},
		{requestID, "stream_read_error"},
		{"ac149-sql-explicit-" + key, "overloaded_error"},
	} {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		requestCtx := context.WithValue(ctx, ctxkey.Group, h.group)
		requestCtx = context.WithValue(requestCtx, ctxkey.RequestID, tc.id)
		c.Request = httptest.NewRequestWithContext(requestCtx, http.MethodPost, path, bytes.NewBufferString(body))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: userID, Concurrency: 10})
		serve(h.handler, c)

		require.Equal(t, http.StatusOK, rec.Code)
		out := rec.Body.String()
		require.Contains(t, out, delta)
		if path == "/v1/responses" {
			require.Equal(t, 1, strings.Count(out, "event: response.failed\n"))
			require.Contains(t, out, `"code":"`+tc.code+`"`)
		} else {
			require.Equal(t, 1, strings.Count(out, `"error":{`))
			code := tc.code
			if path == "/v1/messages" && code == "overloaded_error" {
				// Native Messages maps explicit upstream error events through the failover policy.
				code = "upstream_error"
			}
			require.Contains(t, out, `"type":"`+code+`"`)
		}
		require.NotContains(t, out, successTerminal)
		require.NotContains(t, out, "data: [DONE]")
		require.Equal(t, i+1, h.upstream.callCount(first.ID))
		require.Zero(t, h.upstream.callCount(fallback.ID))
		if i == 0 {
			require.Equal(t, []bool{true}, billing.applied)
		} else {
			require.Equal(t, []bool{true, false}, billing.applied)
		}

		var balance float64
		require.NoError(t, db.QueryRowContext(ctx, `SELECT balance FROM users WHERE id=$1`, userID).Scan(&balance))
		require.InDelta(t, 10-amount, balance, 1e-8)
		var dedup, rows int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_billing_dedup WHERE api_key_id=$1`, apiKeyID).Scan(&dedup))
		require.Equal(t, 1, dedup)
		require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM usage_logs WHERE api_key_id=$1`, apiKeyID).Scan(&rows))
		require.Equal(t, 1, rows)
		var id string
		var accountID int64
		var in, outTokens int
		var cost float64
		require.NoError(t, db.QueryRowContext(ctx, `SELECT request_id,account_id,input_tokens,output_tokens,actual_cost FROM usage_logs WHERE api_key_id=$1`, apiKeyID).Scan(&id, &accountID, &in, &outTokens, &cost))
		// The detached gateway usage context preserves the provider request ID.
		require.Equal(t, "upstream-req", id)
		require.Equal(t, first.ID, accountID)
		require.Equal(t, 1000, in)
		require.Equal(t, 300, outTokens)
		require.InDelta(t, amount, cost, 1e-8)
	}
}
