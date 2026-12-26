package repository

import (
	"context"
	"errors"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/adminduplicateoperation"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

type adminDuplicateOperationRepository struct {
	client *dbent.Client
}

func NewAdminDuplicateOperationRepository(client *dbent.Client) service.AdminDuplicateOperationRepository {
	return &adminDuplicateOperationRepository{client: client}
}

func (r *adminDuplicateOperationRepository) Create(ctx context.Context, operation *service.AdminDuplicateOperation) error {
	if operation == nil {
		return errors.New("admin duplicate operation is nil")
	}

	client := clientFromContext(ctx, r.client)
	builder := client.AdminDuplicateOperation.Create().
		SetID(operation.OperationID).
		SetResourceKind(operation.ResourceKind).
		SetFingerprint(operation.Fingerprint).
		SetTargetID(operation.TargetID)
	if !operation.CreatedAt.IsZero() {
		builder.SetCreatedAt(operation.CreatedAt)
	}

	created, err := builder.Save(ctx)
	if err != nil {
		return err
	}
	operation.OperationID = created.ID
	operation.ResourceKind = created.ResourceKind
	operation.Fingerprint = created.Fingerprint
	operation.TargetID = created.TargetID
	operation.CreatedAt = created.CreatedAt
	return nil
}

func (r *adminDuplicateOperationRepository) GetByOperationID(ctx context.Context, operationID string) (*service.AdminDuplicateOperation, error) {
	client := clientFromContext(ctx, r.client)
	operation, err := client.AdminDuplicateOperation.Query().
		Where(adminduplicateoperation.IDEQ(operationID)).
		Only(ctx)
	if err != nil {
		if dbent.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	return &service.AdminDuplicateOperation{
		OperationID:  operation.ID,
		ResourceKind: operation.ResourceKind,
		Fingerprint:  operation.Fingerprint,
		TargetID:     operation.TargetID,
		CreatedAt:    operation.CreatedAt,
	}, nil
}
