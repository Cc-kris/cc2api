package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// ErrChannelMonitorDuplicateUnsupported is returned when the configured
// repository does not implement the optional duplicate persistence interface.
var ErrChannelMonitorDuplicateUnsupported = infraerrors.InternalServer(
	"CHANNEL_MONITOR_DUPLICATE_UNSUPPORTED", "channel monitor duplication is not supported by this repository",
)

// ErrChannelMonitorDuplicateSourceDeleted is returned when a retried key finds
// a committed copy whose source monitor has since been hard-deleted.
var ErrChannelMonitorDuplicateSourceDeleted = infraerrors.New(http.StatusConflict,
	"CHANNEL_MONITOR_DUPLICATE_SOURCE_DELETED", "the source monitor of this duplicate operation was deleted",
)

// ErrChannelMonitorDuplicateCopyDeleted is returned when a retried key finds a
// committed operation whose copy has since been hard-deleted.
var ErrChannelMonitorDuplicateCopyDeleted = infraerrors.New(http.StatusConflict,
	"CHANNEL_MONITOR_DUPLICATE_COPY_DELETED", "the copy created by this duplicate operation was deleted",
)

// channelMonitorDuplicateRepository is an optional extension of
// ChannelMonitorRepository, kept separate so the shared interface is unchanged.
// The copy and its operation record are committed in one transaction, which is
// what makes a retried Idempotency-Key return exactly one copy.
type channelMonitorDuplicateRepository interface {
	FindDuplicateOperation(ctx context.Context, operationID string) (*AdminDuplicateOperation, error)
	CreateDuplicateCopy(ctx context.Context, monitor *ChannelMonitor, operation *AdminDuplicateOperation) error
}

// channelMonitorDuplicateOperationID derives the idempotency record ID for a
// copy request (the raw key is never stored).
func channelMonitorDuplicateOperationID(sourceID int64, actorScope, operationKey string) string {
	return BuildAdminDuplicateOperationID(
		AdminDuplicateOperationResourceChannelMonitor,
		strings.TrimSpace(actorScope),
		strconv.FormatInt(sourceID, 10),
		strings.TrimSpace(operationKey),
	)
}

// Duplicate creates an inactive copy of sourceID. The API key is decrypted from
// the source and re-encrypted with a fresh nonce, so the stored ciphertext
// differs while the plaintext is identical.
//
// operationKey is the client Idempotency-Key. A retry with the same key for the
// same actor and source returns the committed copy instead of creating another.
func (s *ChannelMonitorService) Duplicate(ctx context.Context, sourceID int64, actorScope, operationKey string, operatorID *int64) (*ChannelMonitor, error) {
	dupRepo, ok := s.repo.(channelMonitorDuplicateRepository)
	if !ok {
		return nil, ErrChannelMonitorDuplicateUnsupported
	}
	operationKey = strings.TrimSpace(operationKey)
	if operationKey == "" {
		return nil, ErrChannelMonitorMissingIdempotencyKey
	}
	operationID := channelMonitorDuplicateOperationID(sourceID, actorScope, operationKey)
	existing, err := s.loadMonitorDuplicate(ctx, dupRepo, sourceID, operationID)
	if err != nil || existing != nil {
		return existing, err
	}

	source, err := s.repo.GetByID(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	plain, err := s.decryptSourceAPIKey(source)
	if err != nil {
		return nil, err
	}
	encrypted, err := s.encryptor.Encrypt(plain)
	if err != nil {
		return nil, fmt.Errorf("encrypt duplicate api key: %w", err)
	}

	operation := &AdminDuplicateOperation{
		OperationID:  operationID,
		ResourceKind: AdminDuplicateOperationResourceChannelMonitor,
		Fingerprint:  duplicateMonitorFingerprint(sourceID),
	}
	createdBy := source.CreatedBy
	if operatorID != nil {
		createdBy = *operatorID
	}
	// Monitor names carry no unique constraint, so a single " (Copy)" suffix is
	// enough; a second duplicate of the same source simply shares the name.
	copied := cloneMonitorForDuplicate(source)
	copied.Name = duplicateMonitorName(source.Name, 1)
	copied.APIKey = encrypted
	copied.Enabled = false
	copied.CreatedBy = createdBy
	if err := dupRepo.CreateDuplicateCopy(ctx, copied, operation); err != nil {
		// A concurrent request with the same key may have committed first.
		existing, findErr := s.loadMonitorDuplicate(ctx, dupRepo, sourceID, operationID)
		if findErr != nil {
			return nil, findErr
		}
		if existing != nil {
			return existing, nil
		}
		return nil, err
	}
	copied.APIKey = plain
	return copied, nil
}

// RecoverDuplicate returns the copy a previous Duplicate call with the same key
// committed. It returns ErrChannelMonitorNotFound when no committed copy exists,
// so the caller can report the original failure.
func (s *ChannelMonitorService) RecoverDuplicate(ctx context.Context, sourceID int64, actorScope, operationKey string) (*ChannelMonitor, error) {
	dupRepo, ok := s.repo.(channelMonitorDuplicateRepository)
	if !ok {
		return nil, ErrChannelMonitorDuplicateUnsupported
	}
	operationKey = strings.TrimSpace(operationKey)
	if operationKey == "" {
		return nil, ErrChannelMonitorMissingIdempotencyKey
	}
	existing, err := s.loadMonitorDuplicate(ctx, dupRepo, sourceID, channelMonitorDuplicateOperationID(sourceID, actorScope, operationKey))
	if err == nil && existing == nil {
		return nil, ErrChannelMonitorNotFound
	}
	return existing, err
}

// loadMonitorDuplicate resolves a committed operation back to a live copy.
// Monitors are hard-deleted, so a committed record whose source or copy is gone
// is reported as a conflict rather than "never committed".
func (s *ChannelMonitorService) loadMonitorDuplicate(ctx context.Context, repo channelMonitorDuplicateRepository, sourceID int64, operationID string) (*ChannelMonitor, error) {
	if operationID == "" {
		return nil, nil
	}
	operation, err := repo.FindDuplicateOperation(ctx, operationID)
	if err != nil || operation == nil {
		return nil, err
	}
	if _, err := s.repo.GetByID(ctx, sourceID); err != nil {
		if errors.Is(err, ErrChannelMonitorNotFound) {
			return nil, ErrChannelMonitorDuplicateSourceDeleted
		}
		return nil, err
	}
	copied, err := s.repo.GetByID(ctx, operation.TargetID)
	if errors.Is(err, ErrChannelMonitorNotFound) {
		return nil, ErrChannelMonitorDuplicateCopyDeleted
	}
	if err != nil {
		return nil, err
	}
	s.decryptInPlace(copied)
	return copied, nil
}

func (s *ChannelMonitorService) decryptSourceAPIKey(source *ChannelMonitor) (string, error) {
	if source == nil {
		return "", ErrChannelMonitorNotFound
	}
	if source.APIKeyDecryptFailed || strings.TrimSpace(source.APIKey) == "" {
		return "", ErrChannelMonitorMissingAPIKey
	}
	plain, err := s.encryptor.Decrypt(source.APIKey)
	if err != nil {
		return "", ErrChannelMonitorAPIKeyDecryptFailed
	}
	return plain, nil
}

// duplicateMonitorName returns " (Copy)" / " (Copy N)", truncated to the
// 100-rune name limit enforced by the ent schema and migration 125.
func duplicateMonitorName(sourceName string, copyNumber int) string {
	if copyNumber < 1 {
		copyNumber = 1
	}
	suffix := " (Copy)"
	if copyNumber > 1 {
		suffix = fmt.Sprintf(" (Copy %d)", copyNumber)
	}
	base := []rune(strings.TrimSpace(sourceName))
	maxBase := 100 - len([]rune(suffix))
	if maxBase < 0 {
		maxBase = 0
	}
	if len(base) > maxBase {
		base = base[:maxBase]
	}
	return string(base) + suffix
}

// cloneMonitorForDuplicate copies the configuration fields that define a
// monitor's behaviour. Identity, timestamps, last-checked state, the enabled
// flag and the encrypted credential are handled by the caller.
func cloneMonitorForDuplicate(source *ChannelMonitor) *ChannelMonitor {
	cloned := &ChannelMonitor{
		Name:             source.Name,
		Provider:         source.Provider,
		Mode:             defaultMonitorMode(source.Mode),
		APIMode:          defaultAPIMode(source.APIMode),
		Endpoint:         source.Endpoint,
		PrimaryModel:     source.PrimaryModel,
		ExtraModels:      append([]string(nil), source.ExtraModels...),
		GroupName:        source.GroupName,
		Enabled:          false,
		IntervalSeconds:  source.IntervalSeconds,
		JitterSeconds:    source.JitterSeconds,
		CreatedBy:        source.CreatedBy,
		ExtraHeaders:     emptyHeadersIfNil(source.ExtraHeaders),
		BodyOverrideMode: defaultBodyMode(source.BodyOverrideMode),
		BodyOverride:     cloneMonitorBodyOverride(source.BodyOverride),
	}
	if source.AccountID != nil {
		accountID := *source.AccountID
		cloned.AccountID = &accountID
	}
	if source.TemplateID != nil {
		templateID := *source.TemplateID
		cloned.TemplateID = &templateID
	}
	return cloned
}

func cloneMonitorBodyOverride(value map[string]any) map[string]any {
	if value == nil {
		return nil
	}
	cloned := make(map[string]any, len(value))
	for key, item := range value {
		cloned[key] = item
	}
	return cloned
}

// duplicateMonitorFingerprint records which resource was copied without storing
// any credential material.
func duplicateMonitorFingerprint(sourceID int64) string {
	return fmt.Sprintf("channel_monitor:%d", sourceID)
}
