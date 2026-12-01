package service

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

var (
	errGrokCatalogSnapshotRepositoryUnavailable = infraerrors.InternalServer(
		"GROK_CATALOG_SNAPSHOT_REPOSITORY_UNAVAILABLE",
		"grok model catalog snapshot repository is unavailable",
	)
	errGrokCatalogAccountMismatch  = errors.New("grok model catalog account mismatch")
	errGrokCatalogConcurrentChange = errors.New("grok model catalog changed concurrently")
)

// GrokCatalogSnapshotRepository is the narrow compare-and-swap capability for one
// observed-model snapshot. It is intentionally not part of AccountRepository.
type GrokCatalogSnapshotRepository interface {
	CompareAndSwapGrokObservedModels(ctx context.Context, id int64, expected, next json.RawMessage) (bool, error)
}

// GrokCatalogGuard is the account state a background catalog write must still
// match inside the same compare-and-swap. It names only the fields that decide
// the endpoint and eligibility of the observed scope.
type GrokCatalogGuard struct {
	Type        string
	Status      string
	Schedulable bool
	ProxyID     *int64
	BaseURL     string
}

// GrokCatalogGuardedSnapshotRepository extends the snapshot CAS with a guard.
// The write applies only while the row still matches guard, so no unlocked
// update path is needed for the background refresh.
type GrokCatalogGuardedSnapshotRepository interface {
	CompareAndSwapGrokObservedModelsGuarded(ctx context.Context, id int64, expected, next json.RawMessage, guard GrokCatalogGuard) (bool, error)
}

// grokCatalogGuardFunc validates the account read for one CAS attempt and returns
// the guard that the write must still match. A returned error aborts without writing.
type grokCatalogGuardFunc func(current *Account) (GrokCatalogGuard, error)

// PersistGrokCatalogObservation merges one observation into the account snapshot.
// The observation is fixed for every attempt; a conflict rereads and merges again,
// at most three times, and never falls back to an unlocked extra update.
func PersistGrokCatalogObservation(ctx context.Context, repo AccountRepository, accountID int64, observation GrokCatalogObservation) (*GrokObservedModelsSnapshot, error) {
	return persistGrokCatalogObservation(ctx, repo, accountID, observation, nil)
}

// persistGrokCatalogObservationGuarded is the background-refresh variant. Every
// attempt reruns guard on the freshly read account, and the write is conditioned
// on that guard inside the database statement. It has no unguarded fallback.
func persistGrokCatalogObservationGuarded(ctx context.Context, repo AccountRepository, accountID int64, observation GrokCatalogObservation, guard grokCatalogGuardFunc) (*GrokObservedModelsSnapshot, error) {
	if guard == nil {
		return nil, errGrokCatalogSnapshotRepositoryUnavailable
	}
	return persistGrokCatalogObservation(ctx, repo, accountID, observation, guard)
}

func persistGrokCatalogObservation(ctx context.Context, repo AccountRepository, accountID int64, observation GrokCatalogObservation, guard grokCatalogGuardFunc) (*GrokObservedModelsSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var (
		cas     GrokCatalogSnapshotRepository
		guarded GrokCatalogGuardedSnapshotRepository
		err     error
	)
	if guard == nil {
		cas, err = grokCatalogSnapshotRepository(repo)
	} else {
		guarded, err = grokCatalogGuardedSnapshotRepository(repo)
	}
	if err != nil {
		return nil, err
	}
	if accountID <= 0 || (observation.Attempt.Scope != nil && observation.Attempt.Scope.AccountID != accountID) {
		return nil, errGrokCatalogAccountMismatch
	}

	for attempt := 0; attempt < 3; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		account, err := repo.GetByID(ctx, accountID)
		if err != nil {
			return nil, err
		}
		if account == nil {
			return nil, ErrAccountNotFound
		}
		if account.ID != accountID || account.Platform != PlatformGrok {
			return nil, errGrokCatalogAccountMismatch
		}
		var catalogGuard GrokCatalogGuard
		if guard != nil {
			catalogGuard, err = guard(account)
			if err != nil {
				return nil, err
			}
		}
		previous := parseGrokObservedModels(account.Extra)
		next, changed, err := MergeGrokCatalogObservation(previous, observation)
		if err != nil {
			return nil, err
		}
		if !changed {
			return next, nil
		}
		var current any
		if account.Extra != nil {
			current = account.Extra[grokObservedModelsExtraKey]
		}
		expectedJSON, err := json.Marshal(current)
		if err != nil {
			return nil, err
		}
		nextJSON, err := json.Marshal(next)
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var applied bool
		if guard == nil {
			applied, err = cas.CompareAndSwapGrokObservedModels(ctx, accountID, expectedJSON, nextJSON)
		} else {
			applied, err = guarded.CompareAndSwapGrokObservedModelsGuarded(ctx, accountID, expectedJSON, nextJSON, catalogGuard)
		}
		if err != nil {
			return nil, err
		}
		if applied {
			return next, nil
		}
	}
	return nil, errGrokCatalogConcurrentChange
}

func grokCatalogSnapshotRepository(repo AccountRepository) (GrokCatalogSnapshotRepository, error) {
	if isNilGrokCatalogValue(repo) {
		return nil, errGrokCatalogSnapshotRepositoryUnavailable
	}
	cas, ok := repo.(GrokCatalogSnapshotRepository)
	if !ok || isNilGrokCatalogValue(cas) {
		return nil, errGrokCatalogSnapshotRepositoryUnavailable
	}
	return cas, nil
}

func grokCatalogGuardedSnapshotRepository(repo AccountRepository) (GrokCatalogGuardedSnapshotRepository, error) {
	if isNilGrokCatalogValue(repo) {
		return nil, errGrokCatalogSnapshotRepositoryUnavailable
	}
	guarded, ok := repo.(GrokCatalogGuardedSnapshotRepository)
	if !ok || isNilGrokCatalogValue(guarded) {
		return nil, errGrokCatalogSnapshotRepositoryUnavailable
	}
	return guarded, nil
}

func isNilGrokCatalogValue(value any) bool {
	if value == nil {
		return true
	}
	rv := reflect.ValueOf(value)
	switch rv.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return rv.IsNil()
	default:
		return false
	}
}
