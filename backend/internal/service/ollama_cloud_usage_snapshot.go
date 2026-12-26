package service

import (
	"context"
	"time"
)

// OllamaCloudUsageSnapshot is the persisted official usage state for one
// Ollama Cloud account. Generation increases on every successful write, so a
// probe that finished late cannot overwrite a newer snapshot (V09-T33a).
type OllamaCloudUsageSnapshot struct {
	AccountID  int64
	Generation int64
	// KeyGroup identifies the API key that produced the windows (see OllamaCloudUsageKeyGroup).
	KeyGroup  string
	Status    string
	Plan      string
	FiveHour  *OllamaCloudUsageWindow
	SevenDay  *OllamaCloudUsageWindow
	FetchedAt *time.Time
	NextDueAt time.Time
	UpdatedAt time.Time
}

// OllamaCloudUsageSnapshotRepository stores snapshots. Writes are compare-and-swap
// on Generation. Implementations return (false, nil) when the stored generation
// no longer matches the expected one.
type OllamaCloudUsageSnapshotRepository interface {
	// Get returns (nil, nil) when the account has no snapshot yet.
	Get(ctx context.Context, accountID int64) (*OllamaCloudUsageSnapshot, error)
	// CompareAndSwap writes next when the stored generation equals expectedGeneration.
	// An expectedGeneration of 0 means "no snapshot yet". On success next.Generation
	// is set to expectedGeneration+1.
	CompareAndSwap(ctx context.Context, expectedGeneration int64, next *OllamaCloudUsageSnapshot) (bool, error)
}

// ollamaCloudUsageAccountSnapshotWriter also guards writes against changes to
// the account row observed before fetching the settings page.
type ollamaCloudUsageAccountSnapshotWriter interface {
	CompareAndSwapForAccount(ctx context.Context, account *Account, expectedGeneration int64, next *OllamaCloudUsageSnapshot, extendCooldownUntil time.Time) (bool, error)
}
