package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"
)

const (
	AdminDuplicateOperationResourceAccount        = "admin.accounts.duplicate"
	AdminDuplicateOperationResourceChannelMonitor = "admin.channel_monitors.duplicate"
)

// AdminDuplicateOperation is the durable idempotency record shared by the
// account and channel-monitor duplication flows. OperationID is derived from
// the actor, source resource, and idempotency key; the raw key is never stored.
type AdminDuplicateOperation struct {
	OperationID  string
	ResourceKind string
	Fingerprint  string
	TargetID     int64
	CreatedAt    time.Time
}

// AdminDuplicateOperationRepository persists duplicate-operation records.
// A missing operation is represented by (nil, nil), which lets callers
// distinguish a first request from a database failure.
type AdminDuplicateOperationRepository interface {
	Create(ctx context.Context, operation *AdminDuplicateOperation) error
	GetByOperationID(ctx context.Context, operationID string) (*AdminDuplicateOperation, error)
}

// BuildAdminDuplicateOperationID derives the stable 64-character operation ID
// required by migration 333. Callers must pass already-normalized scope and
// source values; NUL separators keep adjacent fields unambiguous.
func BuildAdminDuplicateOperationID(resourceKind, actorScope, sourceID, idempotencyKey string) string {
	h := sha256.New()
	_, _ = h.Write([]byte(resourceKind))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(actorScope))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(sourceID))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(idempotencyKey))
	return hex.EncodeToString(h.Sum(nil))
}
