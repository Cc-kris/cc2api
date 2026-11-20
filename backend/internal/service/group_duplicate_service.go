package service

import (
	"context"
	"errors"
	"fmt"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// maxDuplicateGroupNameAttempts bounds the copy-number search for a free name.
const maxDuplicateGroupNameAttempts = 1000

// ErrGroupDuplicateUnsupported is returned when the configured group repository
// does not implement the optional duplicate persistence interface.
var ErrGroupDuplicateUnsupported = infraerrors.InternalServer("GROUP_DUPLICATE_UNSUPPORTED", "group duplication is not supported by this repository")

// groupDuplicateRepository is an optional extension of GroupRepository. It is
// kept separate so the shared GroupRepository interface is unchanged.
type groupDuplicateRepository interface {
	FindByDuplicateOperationID(ctx context.Context, operationID string) (*Group, error)
	CreateFromSource(ctx context.Context, group *Group, sourceGroupID int64) error
}

// DuplicateGroup creates an inactive copy of sourceID with its configuration
// and account bindings. operationKey is the client idempotency key. When the
// same key is retried for the same actor and source, the committed copy is
// returned instead of creating another one.
func (s *GroupService) DuplicateGroup(ctx context.Context, sourceID int64, actorScope, operationKey string) (*Group, error) {
	dupRepo, ok := s.groupRepo.(groupDuplicateRepository)
	if !ok {
		return nil, ErrGroupDuplicateUnsupported
	}
	operationID := duplicateGroupOperationID(sourceID, actorScope, operationKey)
	existing, err := s.loadGroupDuplicate(ctx, dupRepo, operationID)
	if err != nil || existing != nil {
		return existing, err
	}
	source, err := s.groupRepo.GetByID(ctx, sourceID)
	if err != nil {
		return nil, err
	}

	for copyNumber := 1; copyNumber <= maxDuplicateGroupNameAttempts; copyNumber++ {
		name := duplicateGroupName(source.Name, copyNumber)
		exists, existsErr := s.groupRepo.ExistsByName(ctx, name)
		if existsErr != nil {
			return nil, existsErr
		}
		if exists {
			continue
		}
		dup := cloneGroupForDuplicate(source)
		dup.Name = name
		dup.DuplicateOperationID = operationID
		createErr := dupRepo.CreateFromSource(ctx, dup, sourceID)
		if createErr == nil {
			return s.groupRepo.GetByID(ctx, dup.ID)
		}
		if !errors.Is(createErr, ErrGroupExists) {
			return nil, createErr
		}
		// A name race or a concurrent retry with the same key may have won.
		existing, findErr := s.loadGroupDuplicate(ctx, dupRepo, operationID)
		if findErr != nil || existing != nil {
			return existing, findErr
		}
	}
	return nil, fmt.Errorf("no free copy name for group %d after %d attempts", sourceID, maxDuplicateGroupNameAttempts)
}

// RecoverDuplicateGroup returns the copy that a previous DuplicateGroup call
// with the same key committed. It returns ErrGroupNotFound when no committed
// copy exists for that key, so the caller can report the original failure.
func (s *GroupService) RecoverDuplicateGroup(ctx context.Context, sourceID int64, actorScope, operationKey string) (*Group, error) {
	dupRepo, ok := s.groupRepo.(groupDuplicateRepository)
	if !ok {
		return nil, ErrGroupDuplicateUnsupported
	}
	existing, err := s.loadGroupDuplicate(ctx, dupRepo, duplicateGroupOperationID(sourceID, actorScope, operationKey))
	if err == nil && existing == nil {
		return nil, ErrGroupNotFound
	}
	return existing, err
}

func (s *GroupService) loadGroupDuplicate(ctx context.Context, repo groupDuplicateRepository, operationID string) (*Group, error) {
	if operationID == "" {
		return nil, nil
	}
	existing, err := repo.FindByDuplicateOperationID(ctx, operationID)
	if err != nil || existing == nil {
		return nil, err
	}
	return s.groupRepo.GetByID(ctx, existing.ID)
}
