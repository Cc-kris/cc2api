//go:build integration

package handler

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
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
	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

// T28/AC69 handler-to-SQL cooldown fixture for Grok API-key Chat.
//
// The real ChatCompletions handler, RateLimitService and the PostgreSQL account
// repository's SetTempUnschedulable/GetByID run here. Account selection, usage
// logging and the upstream transport stay in-process fixtures. The database is
// reached only through an explicit disposable Unix-socket gate; there is no
// default socket, TCP address, testcontainer or Redis.

const (
	t28AC69PGSocketDirEnv = "SUB2API_T28_AC69_PG_SOCKET_DIR"
	t28AC69PGPortEnv      = "SUB2API_T28_AC69_PG_PORT"
	t28AC69PGDatabaseEnv  = "SUB2API_T28_AC69_PG_DATABASE"
	t28AC69PGUserEnv      = "SUB2API_T28_AC69_PG_USER"
	t28AC69PGDisposable   = "SUB2API_T28_AC69_DISPOSABLE"
	t28AC69LegacyReason   = "grok access or entitlement denied"
)

var (
	t28AC69SocketDirPattern = regexp.MustCompile(`^/[A-Za-z0-9/._-]{1,200}$`)
	t28AC69DatabasePattern  = regexp.MustCompile(`^t28_ac69_[a-z0-9_]{1,40}$`)
	t28AC69UserPattern      = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,31}$`)
)

// openT28AC69CooldownPostgres skips when no gate is configured. A configured but
// malformed gate fails before any dial, so a typo cannot reach another server.
func openT28AC69CooldownPostgres(t *testing.T) *sql.DB {
	t.Helper()
	dir := os.Getenv(t28AC69PGSocketDirEnv)
	if dir == "" {
		t.Skipf("missing gate: set %s, %s, %s, %s and %s=1 to run against a disposable PostgreSQL",
			t28AC69PGSocketDirEnv, t28AC69PGPortEnv, t28AC69PGDatabaseEnv, t28AC69PGUserEnv, t28AC69PGDisposable)
	}
	require.Regexp(t, t28AC69SocketDirPattern, dir, "socket dir must be a plain absolute path")
	require.Equal(t, filepath.Clean(dir), dir, "socket dir must be clean")
	require.Equal(t, "1", os.Getenv(t28AC69PGDisposable), "disposable sentinel is required")
	info, err := os.Stat(dir)
	require.NoError(t, err)
	require.True(t, info.IsDir(), "socket dir must be a directory")

	port, err := strconv.Atoi(os.Getenv(t28AC69PGPortEnv))
	require.NoError(t, err, "port must be numeric")
	require.True(t, port >= 1024 && port <= 65535, "port out of range")
	sock, err := os.Stat(filepath.Join(dir, ".s.PGSQL."+strconv.Itoa(port)))
	require.NoError(t, err, "postgres socket file is missing")
	require.NotZero(t, sock.Mode()&os.ModeSocket, "socket path is not a Unix socket")

	dbName := os.Getenv(t28AC69PGDatabaseEnv)
	require.Regexp(t, t28AC69DatabasePattern, dbName, "database must be a t28_ac69_ disposable name")
	user := os.Getenv(t28AC69PGUserEnv)
	require.Regexp(t, t28AC69UserPattern, user, "user name is malformed")

	// host is a directory, so lib/pq dials only the Unix socket. No TCP host or port is in the DSN.
	dsn := fmt.Sprintf("host=%s port=%d user=%s dbname=%s sslmode=disable connect_timeout=5", dir, port, user, dbName)
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	require.NoError(t, db.PingContext(ctx))
	require.NoError(t, repository.ApplyMigrations(ctx, db))
	return db
}

type t28AC69CooldownWrite struct {
	id     int64
	until  time.Time
	reason string
}

// t28AC69SQLCooldownRepo keeps account selection in memory. Every cooldown write
// is forwarded to the real PostgreSQL account repository.
type t28AC69SQLCooldownRepo struct {
	ac91GrokAccountRepo
	persisted service.AccountRepository
	writes    []t28AC69CooldownWrite
}

func (r *t28AC69SQLCooldownRepo) SetTempUnschedulable(ctx context.Context, id int64, until time.Time, reason string) error {
	r.writes = append(r.writes, t28AC69CooldownWrite{id: id, until: until, reason: reason})
	return r.persisted.SetTempUnschedulable(ctx, id, until, reason)
}

func TestGrokT28AC69ChatCooldownPersistsToPostgres(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := openT28AC69CooldownPostgres(t)
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	persisted := repository.NewAccountRepository(ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db))), db, nil)

	for _, tc := range []struct {
		name         string
		status       int
		body         string
		explicitRule bool
		wantSwitch   bool
		cooldown     time.Duration
		wantLegacy   bool
	}{
		{
			name:       "entitlement 403 switches once and cools only the first account",
			status:     http.StatusForbidden,
			body:       `{"error":{"message":"subscription required fixture"}}`,
			wantSwitch: true,
			cooldown:   30 * time.Minute,
			wantLegacy: true,
		},
		{
			name:         "explicit 403 rule takes precedence over the entitlement default",
			status:       http.StatusForbidden,
			body:         `{"error":{"message":"subscription required fixture"}}`,
			explicitRule: true,
			wantSwitch:   true,
			cooldown:     5 * time.Minute,
		},
		{
			name:       "content policy 403 neither switches nor cools",
			status:     http.StatusForbidden,
			body:       `{"error":{"code":"content_policy_violation","message":"fixture content policy"}}`,
			wantSwitch: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{RunMode: config.RunModeSimple}
			cfg.Default.RateMultiplier = 1
			cfg.Gateway.MaxAccountSwitches = 2
			group := &service.Group{ID: 56600, Platform: service.PlatformGrok, Status: service.StatusActive}
			repo := &t28AC69SQLCooldownRepo{persisted: persisted}
			for priority := range 2 {
				credentials := map[string]any{"api_key": "fixture-only", "base_url": "https://" + t28AC69Host}
				if tc.explicitRule && priority == 0 {
					credentials["temp_unschedulable_enabled"] = true
					credentials["temp_unschedulable_rules"] = []any{map[string]any{
						"error_code":       403,
						"keywords":         []any{"subscription required"},
						"duration_minutes": 5,
					}}
				}
				account := service.Account{
					Name: "t28-ac69-" + uuid.NewString(), Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
					Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: priority, Credentials: credentials,
				}
				require.NoError(t, persisted.Create(ctx, &account))
				account.GroupIDs = []int64{group.ID}
				account.Credentials["api_key"] = "fixture-" + strconv.FormatInt(account.ID, 10)
				repo.accounts = append(repo.accounts, account)
			}
			firstID, secondID := repo.accounts[0].ID, repo.accounts[1].ID
			billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(billing.Stop)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			upstream := &t28AC69Upstream{t: t, client: c, firstBody: tc.body, firstState: tc.status, firstID: firstID}
			c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"`+t28AC69Model+`","stream":true,"messages":[{"role":"user","content":"hello"}]}`))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
				ID: 56603, GroupID: &group.ID, Group: group, User: &service.User{ID: 56604, Status: service.StatusActive},
			})
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 56604})
			usage := &streamBillingUsageLogRepo{}
			rateLimit := service.NewRateLimitService(repo, usage, cfg, nil, nil)
			svc := service.NewOpenAIGatewayService(
				repo, usage, nil, nil, nil, nil, nil, cfg, nil, nil,
				service.NewBillingService(cfg, nil), rateLimit, billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
			)
			h := NewOpenAIGatewayHandler(svc, service.NewConcurrencyService(nil), billing, service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, cfg)
			started := time.Now()
			h.ChatCompletions(c)
			finished := time.Now()
			t.Logf("raw attempt order: %v", upstream.calls)

			if !tc.wantSwitch {
				require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
				require.Equal(t, []int64{firstID}, upstream.calls)
				require.Empty(t, repo.writes)
				require.NotContains(t, rec.Body.String(), "t28-success")
				require.Empty(t, usage.snapshot())
				row, err := persisted.GetByID(ctx, firstID)
				require.NoError(t, err)
				require.Nil(t, row.TempUnschedulableUntil)
				require.Empty(t, row.TempUnschedulableReason)
				untouched, err := persisted.GetByID(ctx, secondID)
				require.NoError(t, err)
				require.Nil(t, untouched.TempUnschedulableUntil)
				require.Empty(t, untouched.TempUnschedulableReason)
				return
			}

			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Equal(t, []int64{firstID, secondID}, upstream.calls)
			// Exactly one write, to the first account. The second account is not touched.
			require.Len(t, repo.writes, 1)
			write := repo.writes[0]
			require.Equal(t, firstID, write.id)
			require.False(t, write.until.Before(started.Add(tc.cooldown)), "cooldown ended too early: %s", write.until)
			require.False(t, write.until.After(finished.Add(tc.cooldown)), "cooldown ended too late: %s", write.until)

			// Read-back from PostgreSQL through the same repository.
			first, err := persisted.GetByID(ctx, firstID)
			require.NoError(t, err)
			require.NotNil(t, first.TempUnschedulableUntil)
			require.WithinDuration(t, write.until, *first.TempUnschedulableUntil, time.Microsecond)
			require.Equal(t, write.reason, first.TempUnschedulableReason)
			if tc.wantLegacy {
				require.Equal(t, t28AC69LegacyReason, first.TempUnschedulableReason)
			} else {
				require.NotEqual(t, t28AC69LegacyReason, first.TempUnschedulableReason, "explicit rule must not fall through to the legacy reason")
			}
			second, err := persisted.GetByID(ctx, secondID)
			require.NoError(t, err)
			require.Nil(t, second.TempUnschedulableUntil)
			require.Empty(t, second.TempUnschedulableReason)

			require.Equal(t, 1, strings.Count(rec.Body.String(), "t28-success"))
			logs := usage.snapshot()
			require.Len(t, logs, 1)
			require.Equal(t, secondID, logs[0].AccountID)
		})
	}
}
