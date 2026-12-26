package repository

import (
	"context"
	"errors"

	dbent "github.com/Wei-Shaw/sub2api/ent"
)

func bindingGroupIDs(id *int64) []int64 {
	if id == nil {
		return nil
	}
	return []int64{*id}
}

// withLiveGroupBindings keeps the shared group lock until the binding commits.
func withLiveGroupBindings(ctx context.Context, client *dbent.Client, ids []int64, bind func(*dbent.Client) error) error {
	if len(ids) == 0 {
		return bind(client)
	}
	tx, err := client.Tx(ctx)
	if err != nil && !errors.Is(err, dbent.ErrTxStarted) {
		return err
	}
	if tx != nil {
		defer func() { _ = tx.Rollback() }()
		client = tx.Client()
	}
	if err := lockLiveGroups(ctx, client, ids, client.Driver().Dialect()); err != nil {
		return err
	}
	if err := bind(client); err != nil {
		return err
	}
	if tx != nil {
		return tx.Commit()
	}
	return nil
}
