package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func (r *usageLogRepository) CreateGrokVideoTaskWithBilling(ctx context.Context, apiKeyID, userID int64, groupID *int64, taskID string, accountID int64, snapshot service.GrokVideoBillingSnapshot) error {
	taskID = strings.TrimSpace(taskID)
	if apiKeyID <= 0 || userID <= 0 || accountID <= 0 || taskID == "" {
		return service.ErrGrokVideoTaskBindingConflict
	}
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	res, err := r.sql.ExecContext(ctx, `
		INSERT INTO grok_video_task_bindings (api_key_id, user_id, group_id, task_id, account_id, billing_snapshot)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb)
		ON CONFLICT (api_key_id, user_id, task_id) DO NOTHING
	`, apiKeyID, userID, groupID, taskID, accountID, string(encoded))
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 1 {
		return err
	}
	existing, err := r.GetGrokVideoTaskBinding(ctx, apiKeyID, userID, groupID, taskID)
	if err == service.ErrUsageLogNotFound {
		return service.ErrGrokVideoTaskBindingConflict
	}
	if err != nil {
		return err
	}
	if existing.AccountID != accountID || (existing.Billing != nil && *existing.Billing != snapshot) {
		return service.ErrGrokVideoTaskBindingConflict
	}
	// Never promote a legacy row, including a replay across the upgrade.
	return nil
}

func (r *usageLogRepository) GetGrokVideoTaskBinding(ctx context.Context, apiKeyID, userID int64, groupID *int64, taskID string) (*service.GrokVideoTaskBinding, error) {
	taskID = strings.TrimSpace(taskID)
	if apiKeyID <= 0 || userID <= 0 || taskID == "" {
		return nil, service.ErrUsageLogNotFound
	}
	rows, err := r.sql.QueryContext(ctx, `
		SELECT account_id, created_at, billing_snapshot, first_completed_at
		FROM grok_video_task_bindings
		WHERE api_key_id = $1 AND user_id = $2 AND task_id = $3 AND group_id IS NOT DISTINCT FROM $4::bigint
	`, apiKeyID, userID, taskID, groupID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return nil, service.ErrUsageLogNotFound
	}
	var binding service.GrokVideoTaskBinding
	var raw []byte
	var completed sql.NullTime
	if err := rows.Scan(&binding.AccountID, &binding.CreatedAt, &raw, &completed); err != nil {
		return nil, err
	}
	binding.FirstCompletedAt = completed.Time
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &binding.Billing); err != nil {
			return nil, err
		}
	}
	return &binding, nil
}

func (r *usageLogRepository) ObserveGrokVideoTaskCompletion(ctx context.Context, apiKeyID, userID int64, groupID *int64, taskID string, accountID int64, observedAt time.Time) (time.Time, error) {
	if observedAt.IsZero() {
		return time.Time{}, service.ErrUsageLogNotFound
	}
	rows, err := r.sql.QueryContext(ctx, `
		UPDATE grok_video_task_bindings
		SET first_completed_at = COALESCE(first_completed_at, $6::timestamptz)
		WHERE api_key_id = $1 AND user_id = $2 AND task_id = $3 AND group_id IS NOT DISTINCT FROM $4::bigint
		  AND account_id = $5 AND billing_snapshot IS NOT NULL
		RETURNING first_completed_at
	`, apiKeyID, userID, strings.TrimSpace(taskID), groupID, accountID, observedAt.UTC())
	if err != nil {
		return time.Time{}, err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return time.Time{}, err
		}
		return time.Time{}, service.ErrUsageLogNotFound
	}
	var first time.Time
	if err := rows.Scan(&first); err != nil {
		return time.Time{}, err
	}
	return first, rows.Close()
}
