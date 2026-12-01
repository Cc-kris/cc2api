//go:build integration

package repository

// AC78 cross-process verification.
//
// The same-process projection test proves that a warm SchedulerCache in the
// writing process observes model cooldowns, clears and generation fences. This
// file closes the remaining gap: the writer and the reader are two distinct OS
// processes. The writer (this test process) mutates the real account row through
// the real repository, enqueues the real scheduler outbox rows and lets the real
// SchedulerSnapshotService publish the real Redis snapshot. Each reader is a
// freshly re-executed copy of this test binary: it owns its own PostgreSQL and
// Redis connections, reads only Redis, and applies the production selection rule
// (Account.IsSchedulableForModelWithContext).
//
// Every reader process is one-shot on purpose: a fresh process cannot inherit
// the writer's process-local memo or grokModelQuotaBlock overlay, so what it
// observes is exactly what the published snapshot says. Readers never touch the
// account row, so they cannot manufacture the state they assert.

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	redisclient "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

const (
	ac78XProcReaderEnv   = "AC78_XPROC_READER"
	ac78XProcSpecEnv     = "AC78_XPROC_READER_SPEC"
	ac78XProcResultEnv   = "AC78_XPROC_READER_RESULT"
	ac78XProcEvidenceEnv = "AC78_XPROC_EVIDENCE_DIR"

	// Redis logical DB reserved for this file. The shared fixture client uses
	// DB 0; a dedicated DB keeps the reader and writer on the same unix-socket
	// Redis instance without inheriting any test key prefix hook.
	ac78XProcRedisDB = 9

	ac78XProcModel   = "grok-4.5"
	ac78XProcSibling = "grok-4.6"
)

type ac78XProcSpec struct {
	// RedisAddr is the host:port of the writer's Redis instance. The reader
	// child must attach to the very same instance; without it the child would
	// start its own container (see TestMain) and read an empty snapshot.
	RedisAddr              string `json:"redis_addr"`
	RedisDB                int    `json:"redis_db"`
	AccountID              int64  `json:"account_id"`
	Model                  string `json:"model"`
	Sibling                string `json:"sibling"`
	ExpectModelSchedulable bool   `json:"expect_model_schedulable"`
	// ExpectGeneration is the raw value of the clear-generation marker the
	// published snapshot must carry; "" means the marker must be absent.
	ExpectGeneration string `json:"expect_generation"`
	WaitTimeoutMS    int    `json:"wait_timeout_ms"`
	ResultPath       string `json:"result_path"`
	Phase            string `json:"phase"`
}

type ac78XProcResult struct {
	PID                int    `json:"pid"`
	Phase              string `json:"phase"`
	AccountID          int64  `json:"account_id"`
	AccountsInSnapshot int    `json:"accounts_in_snapshot"`
	SnapshotHit        bool   `json:"snapshot_hit"`
	ModelSchedulable   bool   `json:"model_schedulable"`
	SiblingSchedulable bool   `json:"sibling_schedulable"`
	Generation         string `json:"generation"`
	PollAttempts       int    `json:"poll_attempts"`
	ObservedUnixNano   int64  `json:"observed_unix_nano"`
	Error              string `json:"error,omitempty"`
}

// TestGrokAC78CrossProcessReader is the reader child entry point. It is skipped
// in the writer process and only does work when the writer re-executes the test
// binary with ac78XProcReaderEnv set.
func TestGrokAC78CrossProcessReader(t *testing.T) {
	if os.Getenv(ac78XProcReaderEnv) == "" {
		t.Skip("reader child entry point: spawned by TestGrokAC78CrossProcessCooldownFence")
	}
	rawSpec := os.Getenv(ac78XProcSpecEnv)
	require.NotEmpty(t, rawSpec, "reader spec env is required")
	resultPath := os.Getenv(ac78XProcResultEnv)
	require.NotEmpty(t, resultPath, "reader result env is required")

	var spec ac78XProcSpec
	require.NoError(t, json.Unmarshal([]byte(rawSpec), &spec))
	require.NotZero(t, spec.AccountID)
	require.NotEmpty(t, spec.Model)
	require.NotEmpty(t, spec.Sibling)

	ctx := t.Context()
	rdb := ac78XProcRedisClient(t, spec.RedisAddr, spec.RedisDB, false)
	cache := NewSchedulerCache(rdb)
	bucket := service.SchedulerBucket{Platform: service.PlatformGrok, Mode: service.SchedulerModeSingle}

	result := ac78XProcResult{
		PID:       os.Getpid(),
		Phase:     spec.Phase,
		AccountID: spec.AccountID,
	}
	waitTimeout := time.Duration(spec.WaitTimeoutMS) * time.Millisecond
	if waitTimeout <= 0 {
		waitTimeout = 20 * time.Second
	}
	deadline := time.Now().Add(waitTimeout)
	for {
		result.PollAttempts++
		accounts, hit, err := cache.GetSnapshot(ctx, bucket)
		if err == nil {
			result.SnapshotHit = hit
			result.AccountsInSnapshot = len(accounts)
			if hit && len(accounts) == 1 && accounts[0].ID == spec.AccountID {
				account := accounts[0]
				generation := ac78XProcGenerationString(account.Extra[service.GrokModelQuotaClearGenerationExtraKey])
				modelSchedulable := account.IsSchedulableForModelWithContext(ctx, spec.Model)
				siblingSchedulable := account.IsSchedulableForModelWithContext(ctx, spec.Sibling)
				result.Generation = generation
				result.ModelSchedulable = modelSchedulable
				result.SiblingSchedulable = siblingSchedulable
				if modelSchedulable == spec.ExpectModelSchedulable &&
					siblingSchedulable &&
					generation == spec.ExpectGeneration {
					result.ObservedUnixNano = time.Now().UnixNano()
					ac78XProcWriteResult(t, resultPath, result)
					return
				}
			}
		}
		if time.Now().After(deadline) {
			result.Error = fmt.Sprintf(
				"timed out after %s: hit=%t accounts=%d model_schedulable=%t sibling_schedulable=%t generation=%q want model_schedulable=%t generation=%q last_err=%v",
				waitTimeout, result.SnapshotHit, result.AccountsInSnapshot,
				result.ModelSchedulable, result.SiblingSchedulable, result.Generation,
				spec.ExpectModelSchedulable, spec.ExpectGeneration, err,
			)
			ac78XProcWriteResult(t, resultPath, result)
			t.Fatalf("%s", result.Error)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestGrokAC78CrossProcessCooldownFence drives the writer side and verifies the
// published snapshot through separate OS processes at every phase:
//
//	baseline          -> model + sibling schedulable, no clear generation
//	block             -> model blocked, sibling still schedulable
//	clear             -> model schedulable again, generation advances
//	stale generation  -> late writer with the pre-clear generation cannot revive the block
//	valid generation  -> a post-clear block with the current generation is applied
func TestGrokAC78CrossProcessCooldownFence(t *testing.T) {
	ctx := t.Context()
	client, db := isolatedSuiteDB(t)
	account := mustCreateGrokCatalogAccount(t, client, fmt.Sprintf("ac78-xproc-%d", time.Now().UnixNano()))
	repo := newAccountRepositoryWithSQL(client, db, nil)
	rdb := ac78XProcRedisClient(t, "", ac78XProcRedisDB, true)
	redisAddr := rdb.Options().Addr
	publisherCache := NewSchedulerCache(rdb)
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Gateway.Scheduling.OutboxPollIntervalSeconds = 1
	publisher := service.NewSchedulerSnapshotService(publisherCache, NewSchedulerOutboxRepository(db), repo, nil, cfg)
	publisher.Start()
	t.Cleanup(publisher.Stop)

	evidenceDir := os.Getenv(ac78XProcEvidenceEnv)
	if evidenceDir == "" {
		evidenceDir = t.TempDir()
	}
	require.NoError(t, os.MkdirAll(evidenceDir, 0o700))
	phaseSeq := 0
	newSpec := func(seq int, phase string, expectModelSchedulable bool, expectGeneration string, waitTimeoutMS int) ac78XProcSpec {
		return ac78XProcSpec{
			RedisAddr:              redisAddr,
			RedisDB:                ac78XProcRedisDB,
			AccountID:              account.ID,
			Model:                  ac78XProcModel,
			Sibling:                ac78XProcSibling,
			ExpectModelSchedulable: expectModelSchedulable,
			ExpectGeneration:       expectGeneration,
			WaitTimeoutMS:          waitTimeoutMS,
			ResultPath:             filepath.Join(evidenceDir, fmt.Sprintf("%02d-%s-child-result.json", seq, phase)),
			Phase:                  phase,
		}
	}
	spawnReader := func(spec ac78XProcSpec) (ac78XProcResult, error, []byte) {
		t.Helper()
		rawSpec, err := json.Marshal(spec)
		require.NoError(t, err)
		exe, err := os.Executable()
		require.NoError(t, err)
		cmd := exec.Command(exe, "-test.run=^TestGrokAC78CrossProcessReader$", "-test.v", "-test.timeout=120s")
		cmd.Env = append(os.Environ(),
			ac78XProcReaderEnv+"=1",
			ac78XProcSpecEnv+"="+string(rawSpec),
			ac78XProcResultEnv+"="+spec.ResultPath,
		)
		output, runErr := cmd.CombinedOutput()
		var result ac78XProcResult
		if rawResult, readErr := os.ReadFile(spec.ResultPath); readErr == nil {
			require.NoError(t, json.Unmarshal(rawResult, &result), "decode reader child result for phase %q", spec.Phase)
		}
		return result, runErr, output
	}
	observe := func(phase string, expectModelSchedulable bool, expectGeneration string) ac78XProcResult {
		t.Helper()
		phaseSeq++
		result, runErr, output := spawnReader(newSpec(phaseSeq, phase, expectModelSchedulable, expectGeneration, 25000))
		require.NoError(t, runErr, "reader child failed for phase %q:\n%s", phase, output)
		require.NotZero(t, result.PID, "reader child result missing for phase %q:\n%s", phase, output)
		require.Empty(t, result.Error, "reader child reported an error for phase %q", phase)
		require.NotEqual(t, os.Getpid(), result.PID, "reader must be a separate OS process")
		require.Equal(t, account.ID, result.AccountID)
		require.True(t, result.SnapshotHit, "reader must read a published snapshot, not fall back to the database")
		require.Equal(t, 1, result.AccountsInSnapshot)
		require.Equal(t, expectModelSchedulable, result.ModelSchedulable, "phase %q model schedulability", phase)
		require.True(t, result.SiblingSchedulable, "phase %q sibling model must stay schedulable", phase)
		require.Equal(t, expectGeneration, result.Generation, "phase %q clear generation", phase)
		t.Logf(
			"phase %-16s child pid=%d attempts=%d model_schedulable=%t sibling_schedulable=%t generation=%q",
			phase, result.PID, result.PollAttempts, result.ModelSchedulable, result.SiblingSchedulable, result.Generation,
		)
		return result
	}
	recordLatency := func(phase string, writeAt time.Time, result ac78XProcResult) {
		t.Helper()
		observed := time.Unix(0, result.ObservedUnixNano)
		require.False(t, observed.Before(writeAt), "phase %q observation predates the write", phase)
		latency := observed.Sub(writeAt)
		require.Less(t, latency, 30*time.Second, "phase %q propagation latency", phase)
		t.Logf("phase %-16s writer->separate-process visibility %s", phase, latency)
		record := map[string]any{
			"phase":               phase,
			"writer_pid":          os.Getpid(),
			"reader_pid":          result.PID,
			"write_unix_nano":     writeAt.UnixNano(),
			"observed_unix_nano":  result.ObservedUnixNano,
			"latency_ms":          float64(latency.Microseconds()) / 1000.0,
			"poll_attempts":       result.PollAttempts,
			"generation":          result.Generation,
			"model_schedulable":   result.ModelSchedulable,
			"sibling_schedulable": result.SiblingSchedulable,
		}
		raw, err := json.MarshalIndent(record, "", "  ")
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(evidenceDir, fmt.Sprintf("%02d-%s-latency.json", phaseSeq, phase)), raw, 0o600))
	}

	// Phase 1: warm published snapshot, nothing blocked yet.
	observe("baseline", true, "")

	// Phase 2: block only the requested model through the real repository and
	// let the real outbox worker publish it.
	deadline := time.Now().UTC().Add(2 * time.Hour)
	blockWriteAt := time.Now()
	require.NoError(t, repo.SetGrokModelRateLimitIfGeneration(ctx, account.ID, ac78XProcModel, deadline, 0))
	result := observe("block", false, "")
	recordLatency("block", blockWriteAt, result)
	requireGrokXProcModelRateLimit(t, db, account.ID, ac78XProcModel, deadline.Format(time.RFC3339))

	// Phase 3: explicit clear. The generation marker advances to "1" and the
	// model must be schedulable again in a fresh reader process.
	clearWriteAt := time.Now()
	require.NoError(t, repo.ClearModelRateLimits(ctx, account.ID))
	result = observe("clear", true, "1")
	recordLatency("clear", clearWriteAt, result)
	requireGrokXProcModelRateLimitsAbsent(t, db, account.ID, "1")

	// Phase 4: a late writer that still carries the pre-clear generation 0 must
	// not revive the block, no matter how long the deadline it requests.
	staleWriteAt := time.Now()
	require.NoError(t, repo.SetGrokModelRateLimitIfGeneration(ctx, account.ID, ac78XProcModel, time.Now().UTC().Add(6*time.Hour), 0))
	result = observe("stale-generation", true, "1")
	recordLatency("stale-generation", staleWriteAt, result)
	requireGrokXProcModelRateLimitsAbsent(t, db, account.ID, "1")

	// Phase 5: a writer on the current generation is not fenced out forever; its
	// block must be published to the separate reader process as well.
	validWriteAt := time.Now()
	require.NoError(t, repo.SetGrokModelRateLimitIfGeneration(ctx, account.ID, ac78XProcModel, deadline, 1))
	result = observe("valid-generation", false, "1")
	recordLatency("valid-generation", validWriteAt, result)
	requireGrokXProcModelRateLimit(t, db, account.ID, ac78XProcModel, deadline.Format(time.RFC3339))

	// Negative control: at this point the published snapshot really is blocked on
	// the current generation, so a reader holding the inverted expectation must
	// time out. This proves the per-phase assertions can actually fail, rather
	// than passing on a stale or locally synthesized state.
	phaseSeq++
	controlSpec := newSpec(phaseSeq, "negative-control", true, "1", 1500)
	controlResult, controlErr, controlOutput := spawnReader(controlSpec)
	require.Error(t, controlErr, "negative control reader must fail while the snapshot is blocked:\n%s", controlOutput)
	require.NotZero(t, controlResult.PID, "negative control reader result missing:\n%s", controlOutput)
	require.True(t, controlResult.SnapshotHit)
	require.False(t, controlResult.ModelSchedulable, "negative control must read the real blocked projection")
	require.True(t, controlResult.SiblingSchedulable)
	require.Contains(t, controlResult.Error, "timed out")
	require.NotEqual(t, os.Getpid(), controlResult.PID)
	t.Logf("phase %-16s inverted-expectation reader timed out as required", "negative-control")

	// Leave the isolated database in the cleared state so the evidence matches
	// the final assertion even if a later reader inspects it.
	require.NoError(t, repo.ClearModelRateLimits(ctx, account.ID))

	summary := map[string]any{
		"account_id":      account.ID,
		"writer_pid":      os.Getpid(),
		"model":           ac78XProcModel,
		"sibling":         ac78XProcSibling,
		"redis_db":        ac78XProcRedisDB,
		"phases_complete": 5,
		"evidence_dir":    evidenceDir,
	}
	rawSummary, err := json.MarshalIndent(summary, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(evidenceDir, "summary.json"), rawSummary, 0o600))
}

func ac78XProcRedisClient(t *testing.T, addr string, db int, flush bool) *redisclient.Client {
	t.Helper()
	var opts redisclient.Options
	if addr != "" {
		// Reader child: attach to the writer's Redis instance. The child must
		// observe the very same snapshot the writer published.
		opts = redisclient.Options{Addr: addr}
	} else {
		require.NotNil(t, integrationRedis, "integration redis fixture is required")
		opts = *integrationRedis.Options()
	}
	opts.DB = db
	rdb := redisclient.NewClient(&opts)
	ctx := context.Background()
	if flush {
		require.NoError(t, rdb.FlushDB(ctx).Err(), "flush dedicated reader/writer redis db")
	}
	t.Cleanup(func() {
		if flush {
			_ = rdb.FlushDB(context.Background()).Err()
		}
		_ = rdb.Close()
	})
	return rdb
}

func ac78XProcGenerationString(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case json.Number:
		return typed.String()
	default:
		return fmt.Sprint(typed)
	}
}

func ac78XProcWriteResult(t *testing.T, path string, result ac78XProcResult) {
	t.Helper()
	raw, err := json.MarshalIndent(result, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, raw, 0o600))
}

// requireGrokXProcModelRateLimit asserts the durable row still carries the
// model deadline exactly as written.
func requireGrokXProcModelRateLimit(t *testing.T, db *sql.DB, id int64, model, want string) {
	t.Helper()
	var resetAt *string
	var generation *string
	require.NoError(t, db.QueryRowContext(context.Background(), `
		SELECT extra #>> ARRAY['model_rate_limits', $2, 'rate_limit_reset_at'],
		       extra ->> $3
		FROM accounts WHERE id = $1`, id, model, service.GrokModelQuotaClearGenerationExtraKey,
	).Scan(&resetAt, &generation))
	require.NotNil(t, resetAt, "model rate limit row must exist")
	require.Equal(t, want, *resetAt)
	if generation != nil {
		require.NotEqual(t, "0", *generation)
	}
}

// requireGrokXProcModelRateLimitsAbsent asserts a cleared row: no model
// deadlines survive and the generation marker holds the expected value.
func requireGrokXProcModelRateLimitsAbsent(t *testing.T, db *sql.DB, id int64, wantGeneration string) {
	t.Helper()
	var limits *string
	var generation *string
	require.NoError(t, db.QueryRowContext(context.Background(), `
		SELECT extra ->> 'model_rate_limits', extra ->> $2
		FROM accounts WHERE id = $1`, id, service.GrokModelQuotaClearGenerationExtraKey,
	).Scan(&limits, &generation))
	require.Nil(t, limits, "model_rate_limits must be absent after clear")
	require.NotNil(t, generation)
	require.Equal(t, wantGeneration, *generation)
}
