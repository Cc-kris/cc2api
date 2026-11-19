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
