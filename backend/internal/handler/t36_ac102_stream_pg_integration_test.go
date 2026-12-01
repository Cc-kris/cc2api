//go:build integration

package handler

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// V06-T36 / AC102：流式 Messages→Chat-only 路径的 SQL 与 Ops 组合闭环。
//
// 这个文件只补 task-evidence 第 654 行标记为「局部」的剩余项：
//   - 流式成功/失败请求在真实 PostgreSQL 上只产生一条 usage_logs、一条
//     usage_billing_dedup、一次余额扣减（内存断言已在 openai_messages_ac102_billing_test.go）；
//   - 流式恢复换号与流内断流各只落一条 ops_error_logs；
//   - 干净流式成功不写 ops_error_logs。
//
// 真实 handler + 真实 Ops 中间件 + 真实 PostgreSQL 仓库；上游是进程内合成
// SSE，账号选择是内存 stub。数据库只通过一次性私有 Unix socket 访问，用
// 显式环境变量闸门，未配置时整组跳过。

const (
	t36AC102PGSocketDirEnv = "SUB2API_T36_AC102_PG_SOCKET_DIR"
	t36AC102PGPortEnv      = "SUB2API_T36_AC102_PG_PORT"
	t36AC102PGDatabaseEnv  = "SUB2API_T36_AC102_PG_DATABASE"
	t36AC102PGUserEnv      = "SUB2API_T36_AC102_PG_USER"
	t36AC102PGDisposable   = "SUB2API_T36_AC102_DISPOSABLE"

	t36AC102ChatBody = `{"model":"gpt-5.4","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"stream sql prompt"}]}`
)

var (
	t36AC102SocketDirPattern = regexp.MustCompile(`^/[A-Za-z0-9/._-]{1,200}$`)
	t36AC102DatabasePattern  = regexp.MustCompile(`^t36_ac102_[a-z0-9_]{1,40}$`)
	t36AC102UserPattern      = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,31}$`)
)

// openT36AC102Postgres mirrors the T28 fixture gate: no gate means skip, a
// malformed gate fails before any dial so a typo cannot reach another server.
func openT36AC102Postgres(t *testing.T) *sql.DB {
	t.Helper()
	dir := os.Getenv(t36AC102PGSocketDirEnv)
	if dir == "" {
		t.Skipf("missing gate: set %s, %s, %s, %s and %s=1 to run against a disposable PostgreSQL",
			t36AC102PGSocketDirEnv, t36AC102PGPortEnv, t36AC102PGDatabaseEnv, t36AC102PGUserEnv, t36AC102PGDisposable)
	}
	require.Regexp(t, t36AC102SocketDirPattern, dir, "socket dir must be a plain absolute path")
	require.Equal(t, filepath.Clean(dir), dir, "socket dir must be clean")
	require.Equal(t, "1", os.Getenv(t36AC102PGDisposable), "disposable sentinel is required")
	info, err := os.Stat(dir)
	require.NoError(t, err)
	require.True(t, info.IsDir(), "socket dir must be a directory")

	port, err := strconv.Atoi(os.Getenv(t36AC102PGPortEnv))
	require.NoError(t, err, "port must be numeric")
	require.True(t, port >= 1024 && port <= 65535, "port out of range")
	sock, err := os.Stat(filepath.Join(dir, ".s.PGSQL."+strconv.Itoa(port)))
	require.NoError(t, err, "postgres socket file is missing")
	require.NotZero(t, sock.Mode()&os.ModeSocket, "socket path is not a Unix socket")

	dbName := os.Getenv(t36AC102PGDatabaseEnv)
	require.Regexp(t, t36AC102DatabasePattern, dbName, "database must be a t36_ac102_ disposable name")
	user := os.Getenv(t36AC102PGUserEnv)
	require.Regexp(t, t36AC102UserPattern, user, "user name is malformed")

	// host is a directory, so lib/pq dials only the Unix socket. No TCP host or port is in the DSN.
	dsn := fmt.Sprintf("host=%s port=%d user=%s dbname=%s sslmode=disable connect_timeout=5", dir, port, user, dbName)
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	require.NoError(t, db.PingContext(ctx))
	require.NoError(t, repository.ApplyMigrations(ctx, db))
	return db
}

type t36AC102Seed struct {
	userID, groupID, apiKeyID int64
	primaryID, secondaryID    int64
}

// seedT36AC102 inserts only the synthetic identity rows that usage_logs foreign
// keys require. accounts rows exist for FK integrity; account selection runs on
// the in-memory stub with the same IDs.
func seedT36AC102(t *testing.T, db *sql.DB, balance string) t36AC102Seed {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	suffix := "t36ac102-" + strings.TrimPrefix(uuid.NewString(), "-")

	var seed t36AC102Seed
	require.NoError(t, db.QueryRowContext(ctx,
		`INSERT INTO users (email, password_hash, balance, status) VALUES ($1, $2, $3, 'active') RETURNING id`,
		suffix+"@fixture.invalid", "fixture-hash", balance).Scan(&seed.userID))
	require.NoError(t, db.QueryRowContext(ctx,
		`INSERT INTO groups (name, status) VALUES ($1, 'active') RETURNING id`,
		suffix+"-group").Scan(&seed.groupID))
	for _, row := range []struct {
		name    string
		dest    *int64
		prioKey string
	}{
		{suffix + "-primary", &seed.primaryID, "0"},
		{suffix + "-secondary", &seed.secondaryID, "1"},
	} {
		require.NoError(t, db.QueryRowContext(ctx,
			`INSERT INTO accounts (name, platform, type, credentials, extra, concurrency, priority, status)
			 VALUES ($1, 'openai', 'apikey', '{}', '{}', 1, $2, 'active') RETURNING id`,
			row.name, row.prioKey).Scan(row.dest))
	}
	require.NoError(t, db.QueryRowContext(ctx,
		`INSERT INTO api_keys (user_id, key, name, group_id, status) VALUES ($1, $2, $3, $4, 'active') RETURNING id`,
		seed.userID, "sk-fixture-"+suffix, suffix+"-key", seed.groupID).Scan(&seed.apiKeyID))
	return seed
}

// t36AC102RequestIDUpstream 让合成上游为每次调用返回唯一的 X-Request-Id。
// 计费与幂等键最终取上游 request id（见 resolveUsageBillingRequestID），
// 因此每个用例都有自己的 usage_logs / usage_billing_dedup 行可回读。
type t36AC102RequestIDUpstream struct {
	*ac102RoutingUpstream
	requestID string
}

func (u *t36AC102RequestIDUpstream) Do(req *http.Request, proxy string, id int64, concurrency int) (*http.Response, error) {
	resp, err := u.ac102RoutingUpstream.Do(req, proxy, id, concurrency)
	if resp != nil && resp.Header != nil {
		resp.Header.Set("X-Request-Id", u.requestID)
	}
	return resp, err
}

func (u *t36AC102RequestIDUpstream) DoWithTLS(req *http.Request, proxy string, id int64, concurrency int, profile *tlsfingerprint.Profile) (*http.Response, error) {
	resp, err := u.ac102RoutingUpstream.DoWithTLS(req, proxy, id, concurrency, profile)
	if resp != nil && resp.Header != nil {
		resp.Header.Set("X-Request-Id", u.requestID)
	}
	return resp, err
}

type t36AC102StreamCase struct {
	name           string
	primaryMode    openai_compat.ResponsesSupportMode
	primarySupport bool
	primarySteps   []streamBillingUpstreamStep
	withBackup     bool
	backupSteps    []streamBillingUpstreamStep
}

// runT36AC102Stream runs one streamed /v1/messages request through the real
// handler, the real Ops middleware (optional) and real PostgreSQL usage,
// billing and Ops repositories. It does not drain the Ops workers.
func runT36AC102Stream(t *testing.T, db *sql.DB, seed t36AC102Seed, tc t36AC102StreamCase, withOps bool) (*httptest.ResponseRecorder, *ac102RoutingUpstream, string) {
	t.Helper()
	return runT36AC102StreamWithRequestID(t, db, seed, tc, withOps, "t36-ac102-"+uuid.NewString())
}

// runT36AC102StreamWithRequestID 允许调用方固定 request id，用于验证同请求重放
// 的幂等行为（usage_logs 唯一键 + usage_billing_dedup）。
func runT36AC102StreamWithRequestID(t *testing.T, db *sql.DB, seed t36AC102Seed, tc t36AC102StreamCase, withOps bool, requestID string) (*httptest.ResponseRecorder, *ac102RoutingUpstream, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	primary := service.Account{
		ID: seed.primaryID, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Priority: 0, Concurrency: 1,
		Credentials: map[string]any{"api_key": "fixture-stream-credential", "base_url": ac102FlowAPIOrigin},
		Extra: map[string]any{
			openai_compat.ExtraKeyResponsesMode:      string(tc.primaryMode),
			openai_compat.ExtraKeyResponsesSupported: tc.primarySupport,
		},
	}
	accounts := []service.Account{primary}
	if tc.withBackup {
		backup := primary
		backup.ID, backup.Priority = seed.secondaryID, 1
		backup.Credentials = map[string]any{"api_key": "fixture-stream-backup-credential", "base_url": ac102FlowAPIOrigin}
		backup.Extra = map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceChatCompletions)}
		accounts = append(accounts, backup)
	}
	steps := map[int64][]streamBillingUpstreamStep{seed.primaryID: tc.primarySteps}
	if tc.withBackup {
		steps[seed.secondaryID] = tc.backupSteps
	}
	upstream := &ac102RoutingUpstream{streamBillingUpstream: newStreamBillingUpstream(steps)}
	upstreamWithID := &t36AC102RequestIDUpstream{ac102RoutingUpstream: upstream, requestID: requestID}

	usageRepo := repository.NewUsageLogRepository(nil, db)
	billingRepo := repository.NewUsageBillingRepository(nil, db)
	cfg := &config.Config{}
	cfg.Default.RateMultiplier = 1
	cfg.Gateway.MaxAccountSwitches = 2
	cfg.Gateway.FailoverSameAccountRetries = 0
	billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, &config.Config{RunMode: config.RunModeSimple}, nil)
	t.Cleanup(billingCache.Stop)
	concurrency := service.NewConcurrencyService(&concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	})
	gateway := service.NewOpenAIGatewayService(
		&openAIWSSilentRetryAccountRepoStub{accounts: accounts},
		usageRepo, billingRepo, nil, nil, nil, nil, cfg, nil, concurrency,
		service.NewBillingService(cfg, nil), nil, billingCache, upstreamWithID, &service.DeferredService{},
		nil, nil, nil, nil, nil, nil, nil,
	)
	h := NewOpenAIGatewayHandler(gateway, concurrency, billingCache, &service.APIKeyService{}, nil, nil, nil, cfg)

	group := &service.Group{
		ID: seed.groupID, Hydrated: true, Platform: service.PlatformOpenAI, Status: service.StatusActive,
		RateMultiplier: 1, AllowMessagesDispatch: true,
	}
	user := &service.User{ID: seed.userID, Balance: 10, Concurrency: 1, Status: service.StatusActive}
	key := &service.APIKey{ID: seed.apiKeyID, UserID: user.ID, User: user, Group: group, GroupID: &group.ID, Status: service.StatusActive}

	router := gin.New()
	if withOps {
		resetOpsErrorLoggerStateForTest(t)
		t.Cleanup(func() { resetOpsErrorLoggerStateForTest(t) })
		opsCfg := &config.Config{}
		opsCfg.Ops.Enabled = true
		ops := service.NewOpsService(repository.NewOpsRepository(db), nil, opsCfg, nil, nil, nil, nil, nil, nil, nil, nil)
		router.Use(OpsErrorLoggerMiddleware(ops))
	}
	router.Use(func(c *gin.Context) {
		c.Writer.Header().Set("X-Request-Id", requestID)
		c.Set(string(middleware.ContextKeyAPIKey), key)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID, Concurrency: 1})
	})
	router.POST("/v1/messages", h.Messages)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// 计费 request id 取自本地 RequestID；两者保持同一个唯一值，便于按请求回读。
	ctx = context.WithValue(ctx, ctxkey.RequestID, requestID)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", strings.NewReader(t36AC102ChatBody)))
	return rec, upstream, requestID
}

type t36AC102UsageRow struct {
	userID, apiKeyID, accountID    int64
	requestID                      string
	model, requestedModel          string
	upstreamModel                  sql.NullString
	inboundEndpoint, upstreamEndpt sql.NullString
	inputTokens, outputTokens      int
	cacheReadTokens                int
	stream                         bool
	actualCost                     string
	rowCount                       int
}

func readT36AC102Usage(t *testing.T, db *sql.DB, requestID string) ([]t36AC102UsageRow, error) {
	t.Helper()
	rows, err := db.Query(`
SELECT user_id, api_key_id, account_id, request_id, model, requested_model,
       upstream_model, inbound_endpoint, upstream_endpoint,
       input_tokens, output_tokens, cache_read_tokens, stream, actual_cost::text
FROM usage_logs WHERE request_id = $1`, requestID)
	if err != nil {
		return nil, err
	}
	defer func() { require.NoError(t, rows.Close()) }()
	var out []t36AC102UsageRow
	for rows.Next() {
		var row t36AC102UsageRow
		require.NoError(t, rows.Scan(&row.userID, &row.apiKeyID, &row.accountID, &row.requestID, &row.model, &row.requestedModel,
			&row.upstreamModel, &row.inboundEndpoint, &row.upstreamEndpt,
			&row.inputTokens, &row.outputTokens, &row.cacheReadTokens, &row.stream, &row.actualCost))
		out = append(out, row)
	}
	require.NoError(t, rows.Err())
	return out, nil
}

func t36AC102Balance(t *testing.T, db *sql.DB, userID int64) string {
	t.Helper()
	var balance string
	require.NoError(t, db.QueryRow(`SELECT balance::text FROM users WHERE id = $1`, userID).Scan(&balance))
	return balance
}

func t36AC102DedupRows(t *testing.T, db *sql.DB, requestID string, apiKeyID int64) int {
	t.Helper()
	var rows int
	require.NoError(t, db.QueryRow(
		`SELECT COUNT(*) FROM usage_billing_dedup WHERE request_id = $1 AND api_key_id = $2`,
		requestID, apiKeyID).Scan(&rows))
	return rows
}

func t36AC102OpsRows(t *testing.T, db *sql.DB, requestID string) int {
	t.Helper()
	var rows int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM ops_error_logs WHERE request_id = $1`, requestID).Scan(&rows))
	return rows
}

// TestT36AC102StreamingChatWritesUsageOncePerRequest 覆盖 AC102 的流式 SQL 侧：
// 成功 Chat 流、恢复换号流、流内断流三类请求各自在 PostgreSQL 上只留一条
// usage_logs、一条 usage_billing_dedup，余额只扣一次。
func TestT36AC102StreamingChatWritesUsageOncePerRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := openT36AC102Postgres(t)

	const wantCost = 900*2.5e-6 + 300*15e-6 + 100*0.25e-6 // gpt-5.4 回退价

	for _, tc := range []struct {
		name       string
		stream     t36AC102StreamCase
		wantStatus int
		wantBackup bool
		wantError  bool
		wantEvent  int
	}{
		{
			name: "clean Chat stream bills once",
			stream: t36AC102StreamCase{
				primaryMode: openai_compat.ResponsesSupportModeForceChatCompletions,
				primarySteps: []streamBillingUpstreamStep{{
					body: ac102PartialTextSSE + ac102PartialUsageSSE + "data: [DONE]\n\n",
				}},
			},
			wantStatus: http.StatusOK, wantEvent: 1,
		},
		{
			name: "recovered Chat 429 bills the backup once",
			stream: t36AC102StreamCase{
				primaryMode: openai_compat.ResponsesSupportModeAuto,
				primarySteps: []streamBillingUpstreamStep{{
					body: ac102FlowRejection, status: http.StatusTooManyRequests,
				}},
				withBackup: true,
				backupSteps: []streamBillingUpstreamStep{{
					body: ac102PartialTextSSE + ac102PartialUsageSSE + "data: [DONE]\n\n",
				}},
			},
			wantStatus: http.StatusOK, wantBackup: true, wantEvent: 2,
		},
		{
			name: "in-band read error keeps the observed usage",
			stream: t36AC102StreamCase{
				primaryMode: openai_compat.ResponsesSupportModeForceChatCompletions,
				primarySteps: []streamBillingUpstreamStep{{
					body: ac102PartialTextSSE + ac102PartialUsageSSE, readErr: io.ErrUnexpectedEOF,
				}},
			},
			wantStatus: http.StatusOK, wantError: true, wantEvent: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seed := seedT36AC102(t, db, "10")
			rec, upstream, requestID := runT36AC102Stream(t, db, seed, tc.stream, false)

			require.Equal(t, tc.wantStatus, rec.Code, rec.Body.String())
			require.Len(t, upstream.requests, tc.wantEvent, "每次客户端请求的上游尝试次数")
			for _, request := range upstream.requests {
				require.Equal(t, "/v1/chat/completions", request.path)
				body := gjson.ParseBytes(request.body)
				require.Equal(t, "gpt-5.4", body.Get("model").String())
				require.True(t, body.Get("stream").Bool())
				require.True(t, body.Get("stream_options.include_usage").Bool(), "Chat 流必须请求最终 usage")
			}
			require.Equal(t, 1, strings.Count(rec.Body.String(), "event: message_start\n"))
			if tc.wantError {
				require.Equal(t, 1, strings.Count(rec.Body.String(), "event: error"))
				require.NotContains(t, rec.Body.String(), "event: message_stop", "断流后不得补 message_stop")
			} else {
				require.Equal(t, 1, strings.Count(rec.Body.String(), "event: message_stop\n"))
				require.NotContains(t, rec.Body.String(), "event: error")
			}

			rows, err := readT36AC102Usage(t, db, requestID)
			require.NoError(t, err)
			require.Len(t, rows, 1, "同一请求只落一条 usage_logs")
			row := rows[0]
			require.EqualValues(t, seed.userID, row.userID)
			require.EqualValues(t, seed.apiKeyID, row.apiKeyID)
			wantAccount := seed.primaryID
			if tc.wantBackup {
				wantAccount = seed.secondaryID
			}
			require.Equal(t, wantAccount, row.accountID)
			require.Equal(t, "gpt-5.4", row.requestedModel)
			require.True(t, row.stream, "usage_logs.stream 必须为 true")
			require.Equal(t, "/v1/messages", row.inboundEndpoint.String)
			require.Equal(t, "/v1/chat/completions", row.upstreamEndpt.String)
			require.Equal(t, 900, row.inputTokens)
			require.Equal(t, 300, row.outputTokens)
			require.Equal(t, 100, row.cacheReadTokens)
			require.InDelta(t, wantCost, mustT36AC102Float(t, row.actualCost), 1e-12)

			require.Equal(t, 1, t36AC102DedupRows(t, db, requestID, seed.apiKeyID), "同一请求只占一个计费幂等键")
			require.InDelta(t, 10-wantCost, mustT36AC102Float(t, t36AC102Balance(t, db, seed.userID)), 1e-8,
				"余额恰好扣一次")
		})
	}
}

func TestT36AC102ChangedStreamNeverDoubleCharges(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := openT36AC102Postgres(t)
	seed := seedT36AC102(t, db, "10")
	stream := t36AC102StreamCase{
		primaryMode: openai_compat.ResponsesSupportModeForceChatCompletions,
		primarySteps: []streamBillingUpstreamStep{{
			body: ac102PartialTextSSE + ac102PartialUsageSSE + "data: [DONE]\n\n",
		}},
	}
	first, _, requestID := runT36AC102Stream(t, db, seed, stream, false)
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	balanceAfterFirst := t36AC102Balance(t, db, seed.userID)

	// 同一 request id 的客户端重放：幂等键已存在，不得再次扣费或新增 usage_logs。
	second, _, replayID := runT36AC102StreamWithRequestID(t, db, seed, stream, false, requestID)
	require.Equal(t, requestID, replayID, "重放必须复用同一个 request id")
	require.Equal(t, http.StatusOK, second.Code, second.Body.String())
	require.Equal(t, 1, t36AC102DedupRows(t, db, requestID, seed.apiKeyID))
	rows, err := readT36AC102Usage(t, db, requestID)
	require.NoError(t, err)
	require.Len(t, rows, 1, "重放请求不得新增用量记录")
	require.Equal(t, balanceAfterFirst, t36AC102Balance(t, db, seed.userID), "重放请求不得再次扣费")
}

// TestT36AC102StreamOpsWritesOneRowPerRequest 覆盖 AC102 的 Ops 侧：
// 流式恢复换号只落一条恢复记录，流内断流只落一条 SLA 记录，干净流式成功不落记录。
func TestT36AC102StreamOpsWritesOneRowPerRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := openT36AC102Postgres(t)

	t.Run("recovered streaming failover writes exactly one row", func(t *testing.T) {
		seed := seedT36AC102(t, db, "10")
		rec, upstream, requestID := runT36AC102Stream(t, db, seed, t36AC102StreamCase{
			primaryMode: openai_compat.ResponsesSupportModeAuto,
			primarySteps: []streamBillingUpstreamStep{{
				body: ac102FlowRejection, status: http.StatusTooManyRequests,
			}},
			withBackup:  true,
			backupSteps: []streamBillingUpstreamStep{{body: ac102StreamDispatchChatSSE}},
		}, true)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.Len(t, upstream.requests, 2, "输出前换号一次")
		require.True(t, StopOpsErrorLogWorkers(), "读回前必须先排空 Ops 队列")

		require.Equal(t, 1, t36AC102OpsRows(t, db, requestID), "同一请求只落一条 Ops 记录")
		var (
			gotAccount, gotStatus, gotUpstreamStatus int64
			gotMessage, gotEvents                    string
		)
		require.NoError(t, db.QueryRow(`
SELECT account_id, status_code, COALESCE(upstream_status_code, 0), COALESCE(error_message, ''), COALESCE(upstream_errors::text, '')
FROM ops_error_logs WHERE request_id = $1`, requestID).Scan(&gotAccount, &gotStatus, &gotUpstreamStatus, &gotMessage, &gotEvents))
		require.EqualValues(t, seed.primaryID, gotAccount, "失败账号是主账号")
		require.EqualValues(t, http.StatusOK, gotStatus)
		require.EqualValues(t, http.StatusTooManyRequests, gotUpstreamStatus)
		require.Contains(t, gotMessage, "Recovered upstream error")
		events := gjson.Parse(gotEvents).Array()
		require.Len(t, events, 1, "只有一次失败的上游尝试")
		require.EqualValues(t, seed.primaryID, events[0].Get("account_id").Int())
		require.EqualValues(t, http.StatusTooManyRequests, events[0].Get("upstream_status_code").Int())
		require.Equal(t, "failover", events[0].Get("kind").String())
		for _, s := range []string{gotMessage, gotEvents} {
			require.NotContains(t, s, "stream sql prompt")
			require.NotContains(t, s, "fixture-stream-credential")
		}
	})

	t.Run("in-band read error writes exactly one stream row", func(t *testing.T) {
		seed := seedT36AC102(t, db, "10")
		rec, _, requestID := runT36AC102Stream(t, db, seed, t36AC102StreamCase{
			primaryMode: openai_compat.ResponsesSupportModeForceChatCompletions,
			primarySteps: []streamBillingUpstreamStep{{
				body: ac102PartialTextSSE + ac102PartialUsageSSE, readErr: io.ErrUnexpectedEOF,
			}},
		}, true)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.True(t, StopOpsErrorLogWorkers(), "读回前必须先排空 Ops 队列")

		require.Equal(t, 1, t36AC102OpsRows(t, db, requestID), "断流只落一条 Ops 记录")
		var (
			gotMessage string
			gotBody    string
			gotStream  bool
			gotStatus  int
		)
		require.NoError(t, db.QueryRow(`
SELECT COALESCE(error_message, ''), COALESCE(error_body, ''), COALESCE(stream, false), COALESCE(status_code, 0)
FROM ops_error_logs WHERE request_id = $1`, requestID).Scan(&gotMessage, &gotBody, &gotStream, &gotStatus))
		require.Equal(t, "Upstream request failed", gotMessage)
		require.Contains(t, gotBody, "stream_usage_incomplete")
		require.True(t, gotStream)
		require.Equal(t, http.StatusBadGateway, gotStatus)
	})

	t.Run("clean stream writes no row", func(t *testing.T) {
		seed := seedT36AC102(t, db, "10")
		rec, _, requestID := runT36AC102Stream(t, db, seed, t36AC102StreamCase{
			primaryMode: openai_compat.ResponsesSupportModeForceChatCompletions,
			primarySteps: []streamBillingUpstreamStep{{
				body: ac102PartialTextSSE + ac102PartialUsageSSE + "data: [DONE]\n\n",
			}},
		}, true)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		require.True(t, StopOpsErrorLogWorkers(), "读回前必须先排空 Ops 队列")
		require.Zero(t, t36AC102OpsRows(t, db, requestID), "成功的 Chat 流不得落 Ops 记录")
	})
}

func mustT36AC102Float(t *testing.T, s string) float64 {
	t.Helper()
	v, err := strconv.ParseFloat(s, 64)
	require.NoError(t, err, "numeric value %q", s)
	return v
}
