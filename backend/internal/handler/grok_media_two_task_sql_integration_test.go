//go:build integration

package handler

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	_ "github.com/Wei-Shaw/sub2api/ent/runtime"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// This file is the handler-to-SQL counterpart of
// grok_media_two_task_attribution_test.go. The same two-task fixture runs
// through real binding, usage, and settlement repositories on a private PG
// Unix socket. It starts no containers and no Redis.

const (
	ac95SocketEnv        = "SUB2API_V06_AC95_PG_SOCKET_DIR"
	ac95PerVideoPriceUSD = 0.25
	ac95Origin           = "https://video-two-task-fixture.invalid"
)

// ac95BindingStore is the binding write surface of the real usage log repository.
// The gateway service reads the same repository through its own private interface.
type ac95BindingStore interface {
	CreateGrokVideoTaskWithBilling(context.Context, int64, int64, *int64, string, int64, service.GrokVideoBillingSnapshot) error
}

// ac95OpenSocketDB connects only to the PG Unix socket named by the environment.
// It skips when the socket variable is unset, and it never starts a container.
func ac95OpenSocketDB(t *testing.T) *sql.DB {
	t.Helper()
	dir := strings.TrimSpace(os.Getenv(ac95SocketEnv))
	if dir == "" {
		t.Skipf("%s is unset; point it at the private PG socket directory to run this SQL test", ac95SocketEnv)
	}
	require.True(t, filepath.IsAbs(dir), "%s must be an absolute socket directory", ac95SocketEnv)
	user := ac95EnvOr("SUB2API_V06_AC95_PG_USER", "postgres")
	name := ac95EnvOr("SUB2API_V06_AC95_PG_DBNAME", "sub2api_test")
	dsn := fmt.Sprintf("postgres:///%s?host=%s&user=%s&sslmode=disable&connect_timeout=5",
		name, url.QueryEscape(dir), url.QueryEscape(user))
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	require.NoError(t, repository.ApplyMigrations(ctx, db))
	return db
}

func ac95EnvOr(name, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return fallback
}

// ac95CountingBilling wraps the real usage billing repository. It records each
// command and counts completed Apply calls, so the test can wait for the
// asynchronous settlements before it reads the database.
type ac95CountingBilling struct {
	service.UsageBillingRepository
	mu       sync.Mutex
	commands []service.UsageBillingCommand
	done     atomic.Int32
}

func (r *ac95CountingBilling) Apply(ctx context.Context, cmd *service.UsageBillingCommand) (*service.UsageBillingApplyResult, error) {
	r.mu.Lock()
	r.commands = append(r.commands, *cmd)
	r.mu.Unlock()
	result, err := r.UsageBillingRepository.Apply(ctx, cmd)
	r.done.Add(1)
	return result, err
}

func (r *ac95CountingBilling) snapshot() []service.UsageBillingCommand {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]service.UsageBillingCommand(nil), r.commands...)
}

// ac95SQLDeps holds the real repositories and the database handle for the fixture.
type ac95SQLDeps struct {
	ctx      context.Context
	db       *sql.DB
	users    service.UserRepository
	keys     service.APIKeyRepository
	accounts service.AccountRepository
	groups   service.GroupRepository
	logs     service.UsageLogRepository
	billing  *ac95CountingBilling
}

// ac95CreateAccount creates a Grok API-key account in the group. The token is
// the account's upstream credential, so the upstream fake can check the owner.
func ac95CreateAccount(t *testing.T, d ac95SQLDeps, groupID int64, token string, priority int) int64 {
	t.Helper()
	account := &service.Account{
		Name: "ac95-" + uuid.NewString(), Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Concurrency: 2, Priority: priority,
		Credentials: map[string]any{"api_key": token, "base_url": ac95Origin}, Extra: map[string]any{},
	}
	require.NoError(t, d.accounts.Create(d.ctx, account))
	require.NoError(t, d.accounts.BindGroups(d.ctx, account.ID, []int64{groupID}))
	return account.ID
}

// ac95CreatePrincipal creates one user with one API key. Its persisted owner
// is the account at ownerAccountID, and the key belongs to the same user.
func ac95CreatePrincipal(t *testing.T, d ac95SQLDeps, groupID int64, label string, ownerAccountID int64, token string) twoTaskSeed {
	t.Helper()
	suffix := uuid.NewString()
	user := &service.User{
		Email: "ac95-" + label + "-" + suffix + "@example.invalid", PasswordHash: "fixture-password-hash",
		Role: service.RoleUser, Status: service.StatusActive, Balance: 100, Concurrency: 5,
	}
	require.NoError(t, d.users.Create(d.ctx, user))
	key := &service.APIKey{UserID: user.ID, GroupID: &groupID, Key: "sk-ac95-" + suffix, Name: "ac95", Status: service.StatusActive}
	require.NoError(t, d.keys.Create(d.ctx, key))
	return twoTaskSeed{
		taskID: "ac95-" + label + "-" + suffix, keyID: key.ID, userID: user.ID,
		accountID: ownerAccountID, apiKey: token,
	}
}

// ac95Balance reads the user balance from the database through the real user repository.
func ac95Balance(t *testing.T, d ac95SQLDeps, userID int64) float64 {
	t.Helper()
	u, err := d.users.GetByID(d.ctx, userID)
	require.NoError(t, err)
	return u.Balance
}

// TestGrokVideoTwoTaskHandlerSQLAttributionAC95T22 runs the two-task attribution
// fixture through GrokVideoContent and GrokVideoStatus, with real binding, usage,
// and settlement repositories on the private socket database.
func TestGrokVideoTwoTaskHandlerSQLAttributionAC95T22(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := ac95OpenSocketDB(t)
	ctx := t.Context()
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	deps := ac95SQLDeps{
		ctx: ctx, db: db,
		users:    repository.NewUserRepository(client, db),
		keys:     repository.NewAPIKeyRepository(client, db),
		accounts: repository.NewAccountRepository(client, db, nil),
		groups:   repository.NewGroupRepository(client, db),
		logs:     repository.NewUsageLogRepository(client, db),
		billing:  &ac95CountingBilling{UsageBillingRepository: repository.NewUsageBillingRepository(client, db)},
	}
	suffix := uuid.NewString()
	price := ac95PerVideoPriceUSD
	group := &service.Group{
		Name: "ac95-" + suffix, Platform: service.PlatformGrok, Status: service.StatusActive,
		SubscriptionType: service.SubscriptionTypeStandard, RateMultiplier: 1,
		AllowImageGeneration: true, VideoPrice480P: &price,
	}
	require.NoError(t, deps.groups.Create(ctx, group))
	groupID := group.ID
	group, err := deps.groups.GetByID(ctx, groupID)
	require.NoError(t, err)
	require.NotNil(t, group.VideoPrice480P)
	require.Equal(t, price, *group.VideoPrice480P)

	// The distractor has the highest priority. Each task's persisted owner must still win.
	distract := ac95CreateAccount(t, deps, groupID, "ac95-distractor-"+suffix, 1)
	ownerA := ac95CreateAccount(t, deps, groupID, "ac95-token-a-"+suffix, 2)
	ownerB := ac95CreateAccount(t, deps, groupID, "ac95-token-b-"+suffix, 3)
	taskA := ac95CreatePrincipal(t, deps, groupID, "a", ownerA, "ac95-token-a-"+suffix)
	taskB := ac95CreatePrincipal(t, deps, groupID, "b", ownerB, "ac95-token-b-"+suffix)
	taskA.videoBytes = "fixture-ac95-a-bytes"
	taskB.videoBytes = "fixture-ac95-b-bytes"
	seeds := map[string]twoTaskSeed{taskA.taskID: taskA, taskB.taskID: taskB}

	// Bindings are written through the real usage log repository, as the create path does.
	snapshot := service.GrokVideoBillingSnapshot{
		Model: "grok-imagine-video-1.5", BillingModel: "grok-imagine-video-1.5",
		UpstreamModel: "grok-imagine-video-1.5", Resolution: "480p", Duration: 1,
	}
	store, ok := deps.logs.(ac95BindingStore)
	require.True(t, ok, "usage log repository must expose the grok video binding writes")
	for _, s := range []twoTaskSeed{taskA, taskB} {
		require.NoError(t, store.CreateGrokVideoTaskWithBilling(ctx, s.keyID, s.userID, &groupID, s.taskID, s.accountID, snapshot))
	}
	baseA := ac95Balance(t, deps, taskA.userID)
	baseB := ac95Balance(t, deps, taskB.userID)

	// Task B reports in_progress on its first status poll, then done. Task A's locator is a
	// relative relay marker, and task B's is an absolute URL on the same origin.
	locators := map[string]string{
		taskA.taskID: "/v1/videos/" + taskA.taskID + "/content",
		taskB.taskID: ac95Origin + "/v1/videos/" + taskB.taskID + "/content",
	}
	statusBody := func(id, status, locator string) string {
		if locator == "" {
			return `{"id":"` + id + `","status":"` + status + `","progress":40}`
		}
		return `{"id":"` + id + `","status":"` + status + `","model":"grok-imagine-video-1.5","progress":100,"video":{"url":"` + locator + `"}}`
	}
	var mu sync.Mutex
	bStatusPolls := 0
	var dispatches []string
	upstream := ac57VideoUpstream(func(req *http.Request, _ string, account int64, _ int) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		rest := strings.TrimPrefix(req.URL.Path, "/v1/videos/")
		taskID := strings.TrimSuffix(rest, "/content")
		kind := "status"
		if taskID != rest {
			kind = "content"
		}
		seed, ok := seeds[taskID]
		require.True(t, ok, "unexpected upstream path %q", req.URL.Path)
		require.Equal(t, seed.accountID, account, "task %s must dispatch through its persisted owner", taskID)
		require.Equal(t, "Bearer "+seed.apiKey, req.Header.Get("Authorization"), "task %s must use its owner's credential", taskID)
		dispatches = append(dispatches, kind+":"+taskID+"@"+fmt.Sprint(account))

		if kind == "content" {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"video/mp4"}},
				Body: io.NopCloser(strings.NewReader(seed.videoBytes))}, nil
		}
		body := ""
		switch taskID {
		case taskA.taskID:
			body = statusBody(taskA.taskID, "done", locators[taskA.taskID])
		case taskB.taskID:
			bStatusPolls++
			if bStatusPolls == 1 {
				body = statusBody(taskB.taskID, "in_progress", "")
			} else {
				body = statusBody(taskB.taskID, "done", locators[taskB.taskID])
			}
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	cfg := &config.Config{RunMode: config.RunModeStandard}
	billing := service.NewBillingCacheService(nil, deps.users, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	cache := newTrackingGrokMediaConcurrencyCache()
	concurrency := service.NewConcurrencyService(cache)
	gateway := service.NewOpenAIGatewayService(
		deps.accounts, deps.logs, deps.billing, deps.users, nil, nil, nil, cfg, nil, concurrency,
		service.NewBillingService(cfg, nil), nil, billing, upstream,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
	)
	h := NewOpenAIGatewayHandler(gateway, concurrency, billing, &service.APIKeyService{}, nil, nil, nil, cfg)

	// call sends a status or content request as the given principal.
	call := func(t *testing.T, s twoTaskSeed, content bool) (int, string, http.Header) {
		t.Helper()
		gid := groupID
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Params = gin.Params{{Key: "request_id", Value: s.taskID}}
		path := "/v1/videos/" + s.taskID
		if content {
			path += "/content"
		}
		c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
			ID: s.keyID, UserID: s.userID, GroupID: &gid, Status: service.StatusActive,
			Group: group,
			User:  &service.User{ID: s.userID, Status: service.StatusActive, Balance: 100},
		})
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: s.userID, Concurrency: 2})
		if content {
			h.GrokVideoContent(c)
		} else {
			h.GrokVideoStatus(c)
		}
		return rec.Code, rec.Body.String(), rec.Header()
	}

	// Task A completes through content first. Its settlement debits only A's user, once.
	code, body, hdr := call(t, taskA, true)
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, taskA.videoBytes, body)
	require.Equal(t, "video/mp4", hdr.Get("Content-Type"))
	require.Eventually(t, func() bool { return deps.billing.done.Load() == 1 }, 5*time.Second, 10*time.Millisecond)
	require.InDelta(t, baseA-ac95PerVideoPriceUSD, ac95Balance(t, deps, taskA.userID), 1e-9)
	require.InDelta(t, baseB, ac95Balance(t, deps, taskB.userID), 1e-9)

	// Task B is in progress on its first status poll, so that poll must not settle.
	code, body, _ = call(t, taskB, false)
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, "in_progress", gjson.Get(body, "status").String())
	require.Equal(t, int32(1), deps.billing.done.Load(), "in_progress must not create a settlement command")

	// Task B completes through status. Its settlement debits only B's user, once.
	code, body, _ = call(t, taskB, false)
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, "done", gjson.Get(body, "status").String())
	require.Eventually(t, func() bool { return deps.billing.done.Load() == 2 }, 5*time.Second, 10*time.Millisecond)
	require.InDelta(t, baseB-ac95PerVideoPriceUSD, ac95Balance(t, deps, taskB.userID), 1e-9)
	require.InDelta(t, baseA-ac95PerVideoPriceUSD, ac95Balance(t, deps, taskA.userID), 1e-9)

	// Cross replays alternate status and content for both tasks. Each done poll submits a
	// settlement command, and the database dedupes it against the first applied one.
	replays := []struct {
		s       twoTaskSeed
		content bool
	}{
		{taskA, true}, {taskA, false}, {taskB, true}, {taskB, false},
	}
	for i, r := range replays {
		code, body, _ = call(t, r.s, r.content)
		require.Equal(t, http.StatusOK, code, body)
		if r.content {
			require.Equal(t, r.s.videoBytes, body)
		} else {
			require.Equal(t, "done", gjson.Get(body, "status").String())
		}
		want := int32(3 + i)
		require.Eventually(t, func() bool { return deps.billing.done.Load() == want }, 5*time.Second, 10*time.Millisecond)
	}
	require.InDelta(t, baseA-ac95PerVideoPriceUSD, ac95Balance(t, deps, taskA.userID), 1e-9)
	require.InDelta(t, baseB-ac95PerVideoPriceUSD, ac95Balance(t, deps, taskB.userID), 1e-9)

	// Every settlement command carries its own task's key, user, key ID, and account.
	commands := deps.billing.snapshot()
	require.Len(t, commands, 6, "one command per done poll: content A, status B, and four replays")
	owners := map[string]twoTaskSeed{
		twoTaskSettlementKey(taskA, groupID): taskA,
		twoTaskSettlementKey(taskB, groupID): taskB,
	}
	require.Len(t, owners, 2, "two tasks must derive distinct settlement keys")
	for _, cmd := range commands {
		s, ok := owners[cmd.RequestID]
		require.True(t, ok, "unexpected settlement key %q", cmd.RequestID)
		requireTaskSettlement(t, cmd, s)
	}

	// The database holds one applied dedup entry and one usage row per task.
	// The replays add neither.
	for _, s := range []twoTaskSeed{taskA, taskB} {
		key := twoTaskSettlementKey(s, groupID)
		var dedup int
		require.NoError(t, db.QueryRowContext(ctx,
			"SELECT count(*) FROM usage_billing_dedup WHERE request_id=$1 AND api_key_id=$2", key, s.keyID).Scan(&dedup))
		require.Equal(t, 1, dedup, "task %s needs exactly one applied dedup entry", s.taskID)

		require.Eventually(t, func() bool {
			var n int
			_ = db.QueryRowContext(ctx, "SELECT count(*) FROM usage_logs WHERE api_key_id=$1 AND video_task_id=$2", s.keyID, s.taskID).Scan(&n)
			return n == 1
		}, 5*time.Second, 10*time.Millisecond)
		var userID, accountID int64
		var videoCount int
		var actual float64
		require.NoError(t, db.QueryRowContext(ctx,
			"SELECT user_id, account_id, video_count, actual_cost FROM usage_logs WHERE api_key_id=$1 AND video_task_id=$2",
			s.keyID, s.taskID).Scan(&userID, &accountID, &videoCount, &actual))
		require.Equal(t, s.userID, userID, "usage row for task %s must bill its own user", s.taskID)
		require.Equal(t, s.accountID, accountID, "usage row for task %s must attribute its own account", s.taskID)
		require.Equal(t, 1, videoCount)
		require.InDelta(t, ac95PerVideoPriceUSD, actual, 1e-9)
	}

	// Each dispatch goes through the task's persisted owner. The replays re-read status before content.
	d := func(kind string, s twoTaskSeed) string { return kind + ":" + s.taskID + "@" + fmt.Sprint(s.accountID) }
	mu.Lock()
	require.Equal(t, []string{
		d("status", taskA), d("content", taskA),
		d("status", taskB),
		d("status", taskB),
		d("status", taskA), d("content", taskA),
		d("status", taskA),
		d("status", taskB), d("content", taskB),
		d("status", taskB),
	}, dispatches)
	mu.Unlock()

	// Cross-principal lookups are denied before any upstream dispatch, on both paths.
	for _, content := range []bool{false, true} {
		code, _, _ = call(t, twoTaskSeed{taskID: taskA.taskID, keyID: taskB.keyID, userID: taskB.userID, accountID: taskA.accountID}, content)
		require.Equal(t, http.StatusNotFound, code)
		code, _, _ = call(t, twoTaskSeed{taskID: taskB.taskID, keyID: taskA.keyID, userID: taskA.userID, accountID: taskB.accountID}, content)
		require.Equal(t, http.StatusNotFound, code)
	}
	mu.Lock()
	require.Len(t, dispatches, 10, "denied cross-task lookups must not reach upstream")
	mu.Unlock()

	acqA, relA := cache.counts(ownerA)
	acqB, relB := cache.counts(ownerB)
	require.Equal(t, relA, acqA, "task A account slots must all be released")
	require.Equal(t, relB, acqB, "task B account slots must all be released")
	acqD, _ := cache.counts(distract)
	require.Zero(t, acqD, "the unrelated distractor account must never be selected")
}
