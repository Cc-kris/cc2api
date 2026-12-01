package repository

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

var accountManagedExtraKeys = [...]string{
	service.GrokObservedModelsExtraKey, service.UpstreamModelMetadataExtraKey,
	service.GrokQuotaObservationExtraKey, service.GrokBillingSnapshotExtraKey,
	service.GrokModelQuotaClearGenerationExtraKey,
}

// mergeManagedCatalogExtra keeps managed observations out of general writes.
// For full Extra replacement, current must come from the row locked for update.
func mergeManagedCatalogExtra(incoming, current map[string]any) map[string]any {
	for _, key := range accountManagedExtraKeys {
		_, supplied := incoming[key]
		_, saved := current[key]
		if !supplied && !saved {
			continue
		}
		extra := maps.Clone(incoming)
		if extra == nil {
			extra = make(map[string]any, 2)
		}
		for _, owned := range accountManagedExtraKeys {
			delete(extra, owned)
			if value, ok := current[owned]; ok {
				extra[owned] = value
			}
		}
		return extra
	}
	return incoming
}

var errGrokCatalogInvalidJSON = errors.New("grok model catalog: invalid json")

const compareAndSwapGrokObservedModelsSQL = `UPDATE accounts
SET extra = jsonb_set(COALESCE(extra, '{}'::jsonb), '{grok_observed_models}', $3::jsonb, true),
    updated_at = NOW()
WHERE id = $1 AND deleted_at IS NULL AND platform = 'grok'
  AND COALESCE(extra -> 'grok_observed_models', 'null'::jsonb) = $2::jsonb`

func (r *accountRepository) CompareAndSwapGrokObservedModels(ctx context.Context, id int64, expected, next json.RawMessage) (bool, error) {
	expectedArg, err := grokCatalogJSONArg(expected)
	if err != nil {
		return false, err
	}
	nextArg, err := grokCatalogJSONArg(next)
	if err != nil {
		return false, err
	}
	result, err := clientFromContext(ctx, r.client).ExecContext(ctx, compareAndSwapGrokObservedModelsSQL, id, expectedArg, nextArg)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if affected == 0 {
		return false, nil
	}
	if dbent.TxFromContext(ctx) == nil {
		r.syncSchedulerAccountSnapshot(ctx, id)
	}
	return true, nil
}

// compareAndSwapGrokObservedModelsGuardedSQL applies the snapshot only while the
// row still has the eligibility and endpoint fields the caller verified. Every
// guard field is compared in the same UPDATE, so no window remains between the
// read and the write.
const compareAndSwapGrokObservedModelsGuardedSQL = `UPDATE accounts
SET extra = jsonb_set(COALESCE(extra, '{}'::jsonb), '{grok_observed_models}', $3::jsonb, true),
    updated_at = NOW()
WHERE id = $1 AND deleted_at IS NULL AND platform = 'grok'
  AND COALESCE(extra -> 'grok_observed_models', 'null'::jsonb) = $2::jsonb
  AND type = $4 AND status = $5 AND schedulable = $6
  AND proxy_id IS NOT DISTINCT FROM $7
  AND COALESCE(credentials ->> 'base_url', '') = $8
  AND (expires_at IS NULL OR NOT auto_pause_on_expired OR expires_at > clock_timestamp())
  AND (overload_until IS NULL OR overload_until <= clock_timestamp())
  AND (rate_limit_reset_at IS NULL OR rate_limit_reset_at <= clock_timestamp())
  AND (temp_unschedulable_until IS NULL OR temp_unschedulable_until <= clock_timestamp())`

func (r *accountRepository) CompareAndSwapGrokObservedModelsGuarded(ctx context.Context, id int64, expected, next json.RawMessage, guard service.GrokCatalogGuard) (bool, error) {
	expectedArg, err := grokCatalogJSONArg(expected)
	if err != nil {
		return false, err
	}
	nextArg, err := grokCatalogJSONArg(next)
	if err != nil {
		return false, err
	}
	var proxyArg any
	if guard.ProxyID != nil {
		proxyArg = *guard.ProxyID
	}
	result, err := clientFromContext(ctx, r.client).ExecContext(ctx, compareAndSwapGrokObservedModelsGuardedSQL,
		id, expectedArg, nextArg, guard.Type, guard.Status, guard.Schedulable, proxyArg, guard.BaseURL)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if affected == 0 {
		return false, nil
	}
	if dbent.TxFromContext(ctx) == nil {
		r.syncSchedulerAccountSnapshot(ctx, id)
	}
	return true, nil
}

func grokCatalogJSONArg(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "null", nil
	}
	if !json.Valid(trimmed) {
		return "", errGrokCatalogInvalidJSON
	}
	return string(trimmed), nil
}
