package service

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

var (
	// ErrAccountDuplicateUnsupported is returned when the configured account
	// repository does not implement the duplicate persistence interface.
	ErrAccountDuplicateUnsupported = infraerrors.InternalServer("ACCOUNT_DUPLICATE_UNSUPPORTED", "account duplication is not supported by this repository")
	// ErrAccountDuplicateSourceDeleted is returned when a retried key finds a
	// committed copy whose source account has since been deleted.
	ErrAccountDuplicateSourceDeleted = infraerrors.Conflict("ACCOUNT_DUPLICATE_SOURCE_DELETED", "the source account of this duplicate operation was deleted")
	// ErrAccountDuplicateCopyDeleted is returned when a retried key finds a
	// committed copy that has since been deleted.
	ErrAccountDuplicateCopyDeleted = infraerrors.Conflict("ACCOUNT_DUPLICATE_COPY_DELETED", "the copy created by this duplicate operation was deleted")
)

// accountDuplicateRepository is an optional extension of AccountRepository. It
// is kept separate so the shared AccountRepository interface is unchanged.
type accountDuplicateRepository interface {
	FindAdminDuplicateOperation(ctx context.Context, operationID string) (*AdminDuplicateOperation, error)
	// CreateDuplicateCopy commits the copy and its operation record in one
	// transaction. A duplicate operation ID makes the transaction fail, so the
	// copy is never persisted twice.
	CreateDuplicateCopy(ctx context.Context, account *Account, operation *AdminDuplicateOperation, operatorID *int64) error
}

// accountDuplicateOperationID derives the idempotency record ID for a copy request.
func accountDuplicateOperationID(sourceID int64, actorScope, operationKey string) string {
	return BuildAdminDuplicateOperationID(
		AdminDuplicateOperationResourceAccount,
		strings.TrimSpace(actorScope),
		strconv.FormatInt(sourceID, 10),
		strings.TrimSpace(operationKey),
	)
}

// DuplicateAccount creates an inactive, unschedulable copy of sourceID.
// operationKey is the client idempotency key. A retry with the same key for the
// same actor and source returns the committed copy instead of creating another.
func (s *adminServiceImpl) DuplicateAccount(ctx context.Context, sourceID int64, actorScope, operationKey string, operatorID *int64) (*Account, error) {
	dupRepo, ok := s.accountRepo.(accountDuplicateRepository)
	if !ok {
		return nil, ErrAccountDuplicateUnsupported
	}
	operationID := accountDuplicateOperationID(sourceID, actorScope, operationKey)
	existing, err := s.loadAccountDuplicate(ctx, dupRepo, sourceID, operationID)
	if err != nil || existing != nil {
		return existing, err
	}
	source, err := s.accountRepo.GetByID(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	copied, err := cloneAccountForDuplicate(source, time.Now())
	if err != nil {
		return nil, err
	}
	operation := &AdminDuplicateOperation{
		OperationID:  operationID,
		ResourceKind: AdminDuplicateOperationResourceAccount,
		Fingerprint:  duplicateAccountFingerprint(sourceID),
	}
	if createErr := dupRepo.CreateDuplicateCopy(ctx, copied, operation, operatorID); createErr != nil {
		// A concurrent request with the same key may have committed first.
		existing, findErr := s.loadAccountDuplicate(ctx, dupRepo, sourceID, operationID)
		if findErr != nil || existing != nil {
			return existing, findErr
		}
		return nil, createErr
	}
	return s.accountRepo.GetByID(ctx, copied.ID)
}

// RecoverDuplicateAccount returns the copy that a previous DuplicateAccount call
// with the same key committed. It returns ErrAccountNotFound when no committed
// copy exists for that key, so the caller can report the original failure.
func (s *adminServiceImpl) RecoverDuplicateAccount(ctx context.Context, sourceID int64, actorScope, operationKey string) (*Account, error) {
	dupRepo, ok := s.accountRepo.(accountDuplicateRepository)
	if !ok {
		return nil, ErrAccountDuplicateUnsupported
	}
	existing, err := s.loadAccountDuplicate(ctx, dupRepo, sourceID, accountDuplicateOperationID(sourceID, actorScope, operationKey))
	if err == nil && existing == nil {
		return nil, ErrAccountNotFound
	}
	return existing, err
}

// loadAccountDuplicate returns the committed copy for operationID. A committed
// copy is only returned while its source account still exists.
func (s *adminServiceImpl) loadAccountDuplicate(ctx context.Context, repo accountDuplicateRepository, sourceID int64, operationID string) (*Account, error) {
	operation, err := repo.FindAdminDuplicateOperation(ctx, operationID)
	if err != nil || operation == nil {
		return nil, err
	}
	if _, err := s.accountRepo.GetByID(ctx, sourceID); err != nil {
		if errors.Is(err, ErrAccountNotFound) {
			return nil, ErrAccountDuplicateSourceDeleted
		}
		return nil, err
	}
	copied, err := s.accountRepo.GetByID(ctx, operation.TargetID)
	if errors.Is(err, ErrAccountNotFound) {
		return nil, ErrAccountDuplicateCopyDeleted
	}
	return copied, err
}
