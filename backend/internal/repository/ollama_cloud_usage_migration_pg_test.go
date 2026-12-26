package repository

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	_ "github.com/lib/pq"
)

// startTempPostgres starts a throwaway PostgreSQL cluster in a test temp dir.
// It listens only on a Unix socket, so no TCP port opens and no shared or
// production database is touched. The test is skipped when the server binaries
// are not on PATH.
func startTempPostgres(t *testing.T) *sql.DB {
	t.Helper()
	initdb, err := exec.LookPath("initdb")
	if err != nil {
		t.Skip("initdb not on PATH; skipping temporary PostgreSQL migration test")
	}
	pgCtl, err := exec.LookPath("pg_ctl")
	if err != nil {
		t.Skip("pg_ctl not on PATH; skipping temporary PostgreSQL migration test")
	}

	// Unix socket paths are capped near 104 bytes on macOS, and t.TempDir paths
	// under /var/folders are too long, so the cluster lives in a short /tmp dir.
	root, err := os.MkdirTemp("/tmp", "t33a-pg-")
	if err != nil {
		t.Fatalf("mkdir temp cluster root: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	dataDir := filepath.Join(root, "data")
	sockDir := filepath.Join(root, "sock")
	if err := os.MkdirAll(sockDir, 0o700); err != nil {
		t.Fatalf("mkdir socket dir: %v", err)
	}
	if out, err := exec.Command(initdb, "-D", dataDir, "-U", "postgres", "--auth=trust", "-E", "UTF8").CombinedOutput(); err != nil {
		t.Fatalf("initdb: %v\n%s", err, out)
	}
	logFile := filepath.Join(root, "pg.log")
	opts := fmt.Sprintf("-k %s -c listen_addresses='' -c fsync=off", sockDir)
	if out, err := exec.Command(pgCtl, "-D", dataDir, "-l", logFile, "-o", opts, "-w", "-t", "60", "start").CombinedOutput(); err != nil {
		t.Fatalf("pg_ctl start: %v\n%s", err, out)
	}
	t.Cleanup(func() {
		_ = exec.Command(pgCtl, "-D", dataDir, "-m", "immediate", "stop").Run()
	})

	dsn := fmt.Sprintf("host=%s user=postgres dbname=postgres sslmode=disable connect_timeout=10", sockDir)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("open temp postgres: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("ping temp postgres: %v", err)
	}
	return db
}

func applyOllamaSnapshotMigration(t *testing.T, db *sql.DB) {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "..", "migrations", "335_ollama_cloud_usage_snapshots.sql"))
	if err != nil {
		t.Fatalf("read migration 335: %v", err)
	}
	if _, err := db.ExecContext(context.Background(), string(body)); err != nil {
		t.Fatalf("apply migration 335: %v", err)
	}
}

func TestOllamaCloudUsageSnapshotRejectsChangedAccount(t *testing.T) {
	db := startTempPostgres(t)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `CREATE TABLE accounts (
		id BIGINT PRIMARY KEY, deleted_at TIMESTAMPTZ, platform TEXT, type TEXT, proxy_id BIGINT,
		rate_limited_at TIMESTAMPTZ, rate_limit_reset_at TIMESTAMPTZ, credentials JSONB, updated_at TIMESTAMPTZ
	);
	CREATE TABLE scheduler_outbox (event_type TEXT, account_id BIGINT, group_id BIGINT, payload JSONB, dedup_key TEXT);
	CREATE UNIQUE INDEX ON scheduler_outbox (dedup_key) WHERE dedup_key IS NOT NULL`); err != nil {
		t.Fatal(err)
	}
	applyOllamaSnapshotMigration(t, db)
	limitedAt := time.Now().UTC().Truncate(time.Second)
	resetAt := limitedAt.Add(time.Minute)
	extendedReset := resetAt.Add(time.Hour)
	account := &service.Account{
		ID: 1, Platform: service.PlatformKimi, Type: service.AccountTypeAPIKey,
		RateLimitedAt: &limitedAt, RateLimitResetAt: &resetAt,
		Credentials: map[string]any{"base_url": "https://ollama.com", "api_key": "synthetic-key", "session_cookie": "session=synthetic"},
	}
	const seed = `INSERT INTO accounts (id, platform, type, rate_limited_at, rate_limit_reset_at, credentials)
		VALUES (1, 'kimi', 'apikey', $1, $2, '{"base_url":"https://ollama.com","api_key":"synthetic-key","session_cookie":"session=synthetic"}')
		ON CONFLICT (id) DO UPDATE SET deleted_at = NULL, rate_limited_at = $1, rate_limit_reset_at = $2, credentials = excluded.credentials`
	repo := &ollamaCloudUsageSnapshotRepository{db: db}
	for _, tc := range []struct{ name, change string }{
		{"current account", ""},
		{"admin clear", `rate_limited_at = NULL, rate_limit_reset_at = NULL`},
		{"new cooldown", `rate_limit_reset_at = rate_limit_reset_at + interval '1 second'`},
		{"rotated key", `credentials = credentials || '{"api_key":"new-key"}'`},
		{"replaced session", `credentials = credentials || '{"session_cookie":"session=new"}'`},
		{"deleted account", `deleted_at = now()`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := db.ExecContext(ctx, seed, limitedAt, resetAt); err != nil {
				t.Fatal(err)
			}
			expectedGen := int64(0)
			if tc.change != "" {
				expectedGen = 1
				if _, err := db.ExecContext(ctx, `UPDATE accounts SET `+tc.change+` WHERE id = 1`); err != nil {
					t.Fatal(err)
				}
			}
			next := &service.OllamaCloudUsageSnapshot{
				AccountID: account.ID, KeyGroup: service.OllamaCloudUsageKeyGroup(account), Status: service.OllamaCloudUsageStatusOK,
			}
			written, err := repo.CompareAndSwapForAccount(ctx, account, expectedGen, next, extendedReset)
			if err != nil || written != (tc.change == "") {
				t.Fatalf("CompareAndSwapForAccount = %v, %v", written, err)
			}
			var extended bool
			if err := db.QueryRowContext(ctx, `SELECT COALESCE(rate_limit_reset_at = $2, false) FROM accounts WHERE id = $1`, account.ID, extendedReset).Scan(&extended); err != nil || extended != written {
				t.Fatalf("cooldown extension = %v, %v; write = %v", extended, err, written)
			}
			stored, err := repo.Get(ctx, account.ID)
			if err != nil || stored == nil || stored.Generation != 1 {
				t.Fatalf("expected generation 1 after guarded write, got %+v, %v", stored, err)
			}
		})
	}
}

func TestOllamaCloudUsageSnapshotMigrationReplayIsIdempotent(t *testing.T) {
	db := startTempPostgres(t)
	ctx := context.Background()

	// accounts is a minimal stand-in: the migration only needs its id primary key.
	if _, err := db.ExecContext(ctx, `CREATE TABLE accounts (id BIGSERIAL PRIMARY KEY)`); err != nil {
		t.Fatalf("create accounts stub: %v", err)
	}

	applyOllamaSnapshotMigration(t, db)
	applyOllamaSnapshotMigration(t, db) // second pass must be a no-op

	var tables int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_name = 'ollama_cloud_usage_snapshots'`).Scan(&tables); err != nil {
		t.Fatalf("check table: %v", err)
	}
	if tables != 1 {
		t.Fatalf("expected one snapshot table after replay, got %d", tables)
	}
	var indexes int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pg_indexes WHERE indexname = 'idx_ollama_cloud_usage_snapshots_next_due_at'`).Scan(&indexes); err != nil {
		t.Fatalf("check index: %v", err)
	}
	if indexes != 1 {
		t.Fatalf("expected the due index after replay, got %d", indexes)
	}

	if _, err := db.ExecContext(ctx, `INSERT INTO accounts (id) VALUES (1)`); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO ollama_cloud_usage_snapshots (account_id, generation, key_group, status) VALUES (1, 3, 'k', 'ok')`); err != nil {
		t.Fatalf("insert snapshot: %v", err)
	}

	// Replay after data exists: IF NOT EXISTS must keep the row and its generation.
	applyOllamaSnapshotMigration(t, db)
	var gen int64
	if err := db.QueryRowContext(ctx, `SELECT generation FROM ollama_cloud_usage_snapshots WHERE account_id = 1`).Scan(&gen); err != nil {
		t.Fatalf("row lost after replay: %v", err)
	}
	if gen != 3 {
		t.Fatalf("replay changed generation: got %d want 3", gen)
	}

	// CHECK constraints from the migration must reject bad state.
	if _, err := db.ExecContext(ctx, `INSERT INTO accounts (id) VALUES (2)`); err != nil {
		t.Fatalf("insert second account: %v", err)
	}
	_, err := db.ExecContext(ctx, `INSERT INTO ollama_cloud_usage_snapshots (account_id, generation, status) VALUES (2, -1, 'ok')`)
	if err == nil || !strings.Contains(err.Error(), "check") {
		t.Fatalf("negative generation must violate CHECK, got %v", err)
	}
	_, err = db.ExecContext(ctx, `INSERT INTO ollama_cloud_usage_snapshots (account_id, generation, status) VALUES (2, 0, 'bogus')`)
	if err == nil || !strings.Contains(err.Error(), "check") {
		t.Fatalf("unknown status must violate CHECK, got %v", err)
	}

	// Deleting the account cascades to its snapshot.
	if _, err := db.ExecContext(ctx, `DELETE FROM accounts WHERE id = 1`); err != nil {
		t.Fatalf("delete account: %v", err)
	}
	var left int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM ollama_cloud_usage_snapshots WHERE account_id = 1`).Scan(&left); err != nil {
		t.Fatalf("count snapshots: %v", err)
	}
	if left != 0 {
		t.Fatalf("snapshot must cascade with its account, %d rows left", left)
	}
}
