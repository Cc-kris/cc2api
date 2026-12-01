package repository

import (
	"context"
	"errors"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	dbaccount "github.com/Wei-Shaw/sub2api/ent/account"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// RecordGrokQuotaProbeObservation serializes the read/merge/write with other
// observations and ordinary Extra edits. It never writes scheduling columns.
func (r *accountRepository) RecordGrokQuotaProbeObservation(ctx context.Context, id int64, probe service.GrokQuotaProbeObservation) (bool, error) {
	client := clientFromContext(ctx, r.client)
	var tx *dbent.Tx
	if dbent.TxFromContext(ctx) == nil {
		var err error
		tx, err = client.Tx(ctx)
		if err != nil && !errors.Is(err, dbent.ErrTxStarted) {
			return false, err
		}
		if tx != nil {
			defer func() { _ = tx.Rollback() }()
			client = tx.Client()
		}
	}
	row, err := client.Account.Query().Where(dbaccount.IDEQ(id), dbaccount.PlatformEQ(service.PlatformGrok), dbaccount.TypeEQ(service.AccountTypeOAuth)).ForUpdate().Only(ctx)
	if err != nil {
		return false, translatePersistenceError(err, service.ErrAccountNotFound, nil)
	}
	patch := service.MergeGrokQuotaProbeObservation(row.Extra, probe)
	if len(patch) == 0 {
		return false, nil
	}
	if row.Extra == nil {
		row.Extra = make(map[string]any, len(patch))
	}
	for key, value := range patch {
		row.Extra[key] = value
	}
	if err := client.Account.UpdateOneID(id).SetExtra(row.Extra).Exec(ctx); err != nil {
		return false, translatePersistenceError(err, service.ErrAccountNotFound, nil)
	}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return false, err
		}
		r.syncSchedulerAccountSnapshot(ctx, id)
	}
	return true, nil
}
