package repository

import (
	"context"
	"errors"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/adminduplicateoperation"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// FindDuplicateOperation returns the committed duplicate operation for
// operationID, or nil when no operation has that ID.
func (r *channelMonitorRepository) FindDuplicateOperation(ctx context.Context, operationID string) (*service.AdminDuplicateOperation, error) {
	client := clientFromContext(ctx, r.client)
	row, err := client.AdminDuplicateOperation.Query().
		Where(adminduplicateoperation.IDEQ(operationID)).
		Only(ctx)
	if dbent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &service.AdminDuplicateOperation{
		OperationID:  row.ID,
		ResourceKind: row.ResourceKind,
		Fingerprint:  row.Fingerprint,
		TargetID:     row.TargetID,
		CreatedAt:    row.CreatedAt,
	}, nil
}

// CreateDuplicateCopy commits the copied monitor and its operation record in one
// transaction. A duplicate operation ID fails the transaction, so a retried
// Idempotency-Key can never persist a second copy.
func (r *channelMonitorRepository) CreateDuplicateCopy(ctx context.Context, monitor *service.ChannelMonitor, operation *service.AdminDuplicateOperation) error {
	if monitor == nil || operation == nil {
		return errors.New("channel monitor duplicate: nil input")
	}
	client := clientFromContext(ctx, r.client)
	tx, err := client.Tx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	txClient := tx.Client()

	created, err := newChannelMonitorCreate(txClient, monitor).Save(ctx)
	if err != nil {
		return translatePersistenceError(err, service.ErrChannelMonitorNotFound, nil)
	}

	builder := txClient.AdminDuplicateOperation.Create().
		SetID(operation.OperationID).
		SetResourceKind(operation.ResourceKind).
		SetFingerprint(operation.Fingerprint).
		SetTargetID(created.ID)
	if !operation.CreatedAt.IsZero() {
		builder.SetCreatedAt(operation.CreatedAt)
	}
	if _, err := builder.Save(ctx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}

	monitor.ID = created.ID
	monitor.CreatedAt = created.CreatedAt
	monitor.UpdatedAt = created.UpdatedAt
	operation.TargetID = created.ID
	return nil
}
