package repository

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

type ollamaCloudUsageSnapshotRepository struct {
	db *sql.DB
}

func NewOllamaCloudUsageSnapshotRepository(db *sql.DB) service.OllamaCloudUsageSnapshotRepository {
	return &ollamaCloudUsageSnapshotRepository{db: db}
}

var errOllamaCloudUsageSnapshotRepoUnavailable = errors.New("ollama cloud usage snapshot repository is unavailable")

func (r *ollamaCloudUsageSnapshotRepository) Get(ctx context.Context, accountID int64) (*service.OllamaCloudUsageSnapshot, error) {
	if r == nil || r.db == nil {
		return nil, errOllamaCloudUsageSnapshotRepoUnavailable
	}
	row := r.db.QueryRowContext(ctx, `
		SELECT account_id, generation, key_group, status, plan,
		       five_hour_used_percent, five_hour_reset_at, five_hour_reset_text,
		       seven_day_used_percent, seven_day_reset_at, seven_day_reset_text,
		       fetched_at, next_due_at, updated_at
		FROM ollama_cloud_usage_snapshots
		WHERE account_id = $1`, accountID)

	var (
		snap                             service.OllamaCloudUsageSnapshot
		fiveUsed, sevenUsed              sql.NullFloat64
		fiveReset, sevenReset, fetchedAt sql.NullTime
		fiveText, sevenText              string
	)
	err := row.Scan(
		&snap.AccountID, &snap.Generation, &snap.KeyGroup, &snap.Status, &snap.Plan,
		&fiveUsed, &fiveReset, &fiveText,
		&sevenUsed, &sevenReset, &sevenText,
		&fetchedAt, &snap.NextDueAt, &snap.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	snap.FiveHour = windowFromNullable(fiveUsed, fiveReset, fiveText)
	snap.SevenDay = windowFromNullable(sevenUsed, sevenReset, sevenText)
	if fetchedAt.Valid {
		t := fetchedAt.Time
		snap.FetchedAt = &t
	}
	return &snap, nil
}

func (r *ollamaCloudUsageSnapshotRepository) CompareAndSwap(ctx context.Context, expectedGeneration int64, next *service.OllamaCloudUsageSnapshot) (bool, error) {
	if r == nil || r.db == nil {
		return false, errOllamaCloudUsageSnapshotRepoUnavailable
	}
	return compareAndSwapOllamaSnapshot(ctx, r.db, expectedGeneration, next)
}

func (r *ollamaCloudUsageSnapshotRepository) CompareAndSwapForAccount(ctx context.Context, account *service.Account, expectedGeneration int64, next *service.OllamaCloudUsageSnapshot, extendCooldownUntil time.Time) (bool, error) {
	if r == nil || r.db == nil {
		return false, errOllamaCloudUsageSnapshotRepoUnavailable
	}
	if !service.IsOllamaCloudUsageAccount(account) || next == nil || account.ID != next.AccountID ||
		next.KeyGroup == "" || next.KeyGroup != service.OllamaCloudUsageKeyGroup(account) {
		return false, errors.New("invalid ollama cloud usage account snapshot write")
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()

	// Lock the live account through the snapshot write. Ignore unrelated
	// changes such as last-used timestamps, which can advance on every request.
	var id int64
	session, _ := account.Credentials[service.OllamaCloudSessionCookieCredential].(string)
	err = tx.QueryRowContext(ctx, `
		SELECT id FROM accounts
		WHERE id = $1 AND deleted_at IS NULL AND platform = $2 AND type = $3
			AND proxy_id IS NOT DISTINCT FROM $4
			AND rate_limited_at IS NOT DISTINCT FROM $5 AND rate_limit_reset_at IS NOT DISTINCT FROM $6
			AND credentials -> 'base_url' = to_jsonb($7::text)
			AND credentials -> 'api_key' = to_jsonb($8::text)
			AND COALESCE(credentials ->> $9::text, '') = $10
		FOR UPDATE`, account.ID, account.Platform, account.Type, account.ProxyID,
		account.RateLimitedAt, account.RateLimitResetAt, account.GetCredential("base_url"), account.GetCredential("api_key"),
		service.OllamaCloudSessionCookieCredential, session).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	candidate := *next
	written, err := compareAndSwapOllamaSnapshot(ctx, tx, expectedGeneration, &candidate)
	if err != nil || !written {
		return written, err
	}
	if account.RateLimitResetAt != nil && extendCooldownUntil.After(*account.RateLimitResetAt) {
		if _, err := tx.ExecContext(ctx, `UPDATE accounts SET rate_limit_reset_at = $2, updated_at = now() WHERE id = $1`, id, extendCooldownUntil); err != nil {
			return false, err
		}
		if err := enqueueSchedulerOutbox(ctx, tx, service.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	next.Generation = candidate.Generation
	return true, nil
}

func compareAndSwapOllamaSnapshot(ctx context.Context, db sqlExecutor, expectedGeneration int64, next *service.OllamaCloudUsageSnapshot) (bool, error) {
	if next == nil || next.AccountID <= 0 || expectedGeneration < 0 {
		return false, errors.New("invalid ollama cloud usage snapshot write")
	}
	nextGeneration := expectedGeneration + 1
	five := windowColumns(next.FiveHour)
	seven := windowColumns(next.SevenDay)
	fetched := ollamaSnapshotNullTime(next.FetchedAt)
	nextDue := next.NextDueAt
	if nextDue.IsZero() {
		nextDue = time.Now()
	}

	var (
		result sql.Result
		err    error
	)
	if expectedGeneration == 0 {
		result, err = db.ExecContext(ctx, `
			INSERT INTO ollama_cloud_usage_snapshots (
				account_id, generation, key_group, status, plan,
				five_hour_used_percent, five_hour_reset_at, five_hour_reset_text,
				seven_day_used_percent, seven_day_reset_at, seven_day_reset_text,
				fetched_at, next_due_at, updated_at
			) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, now())
			ON CONFLICT (account_id) DO NOTHING`,
			next.AccountID, nextGeneration, next.KeyGroup, next.Status, next.Plan,
			five.used, five.resetAt, five.text,
			seven.used, seven.resetAt, seven.text,
			fetched, nextDue,
		)
	} else {
		result, err = db.ExecContext(ctx, `
			UPDATE ollama_cloud_usage_snapshots
			SET generation = $3, key_group = $4, status = $5, plan = $6,
			    five_hour_used_percent = $7, five_hour_reset_at = $8, five_hour_reset_text = $9,
			    seven_day_used_percent = $10, seven_day_reset_at = $11, seven_day_reset_text = $12,
			    fetched_at = $13, next_due_at = $14, updated_at = now()
			WHERE account_id = $1 AND generation = $2`,
			next.AccountID, expectedGeneration, nextGeneration, next.KeyGroup, next.Status, next.Plan,
			five.used, five.resetAt, five.text,
			seven.used, seven.resetAt, seven.text,
			fetched, nextDue,
		)
	}
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if affected != 1 {
		return false, nil
	}
	next.Generation = nextGeneration
	return true, nil
}

type ollamaWindowColumns struct {
	used    sql.NullFloat64
	resetAt sql.NullTime
	text    string
}

func windowColumns(w *service.OllamaCloudUsageWindow) ollamaWindowColumns {
	if w == nil {
		return ollamaWindowColumns{}
	}
	return ollamaWindowColumns{
		used:    sql.NullFloat64{Float64: w.UsedPercent, Valid: true},
		resetAt: ollamaSnapshotNullTime(w.ResetAt),
		text:    w.ResetText,
	}
}

func windowFromNullable(used sql.NullFloat64, resetAt sql.NullTime, text string) *service.OllamaCloudUsageWindow {
	if !used.Valid {
		return nil
	}
	w := &service.OllamaCloudUsageWindow{UsedPercent: used.Float64, ResetText: text}
	if resetAt.Valid {
		t := resetAt.Time
		w.ResetAt = &t
	}
	return w
}

func ollamaSnapshotNullTime(t *time.Time) sql.NullTime {
	if t == nil {
		return sql.NullTime{}
	}
	return sql.NullTime{Time: *t, Valid: true}
}
