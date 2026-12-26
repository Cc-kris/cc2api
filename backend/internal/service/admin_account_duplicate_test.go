package service

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

// fakeAccountDuplicateRepo embeds AccountRepository so only the methods used by
// the duplicate flow need implementations. It models the operation table: a
// duplicate operation ID that already exists makes CreateDuplicateCopy fail, the
// way the repository transaction fails on the primary key.
type fakeAccountDuplicateRepo struct {
	AccountRepository
	mu       sync.Mutex
	accounts map[int64]*Account
	ops      map[string]*AdminDuplicateOperation
	nextID   int64
}

func newFakeAccountDuplicateRepo(sources ...*Account) *fakeAccountDuplicateRepo {
	repo := &fakeAccountDuplicateRepo{
		accounts: make(map[int64]*Account),
		ops:      make(map[string]*AdminDuplicateOperation),
		nextID:   100,
	}
	for _, source := range sources {
		repo.accounts[source.ID] = source
	}
	return repo
}

func (f *fakeAccountDuplicateRepo) GetByID(_ context.Context, id int64) (*Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	account, ok := f.accounts[id]
	if !ok {
		return nil, ErrAccountNotFound
	}
	cloned := *account
	return &cloned, nil
}

func (f *fakeAccountDuplicateRepo) FindAdminDuplicateOperation(_ context.Context, operationID string) (*AdminDuplicateOperation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	op, ok := f.ops[operationID]
	if !ok {
		return nil, nil
	}
	cloned := *op
	return &cloned, nil
}

func (f *fakeAccountDuplicateRepo) CreateDuplicateCopy(_ context.Context, account *Account, operation *AdminDuplicateOperation, _ *int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, exists := f.ops[operation.OperationID]; exists {
		return errors.New("duplicate operation id already exists")
	}
	f.nextID++
	account.ID = f.nextID
	stored := *account
	f.accounts[stored.ID] = &stored
	f.ops[operation.OperationID] = &AdminDuplicateOperation{
		OperationID:  operation.OperationID,
		ResourceKind: operation.ResourceKind,
		Fingerprint:  operation.Fingerprint,
		TargetID:     stored.ID,
	}
	operation.TargetID = stored.ID
	return nil
}

func (f *fakeAccountDuplicateRepo) deleteAccount(id int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.accounts, id)
}

func (f *fakeAccountDuplicateRepo) liveCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.accounts)
}

func newDuplicateSourceAccount(id int64) *Account {
	notes := "primary"
	rate := 1.5
	multiplier := decimal.NewFromFloat(0.8)
	return &Account{
		ID:                     id,
		Name:                   "Source",
		Notes:                  &notes,
		Platform:               "openai",
		Type:                   AccountTypeAPIKey,
		Credentials:            map[string]any{"api_key": "sk-PLAIN-SECRET-VALUE", "base_url": "https://upstream.example"},
		Extra:                  map[string]any{"codex_fingerprint_seed": "seed-from-source", "label": "kept"},
		Concurrency:            3,
		Priority:               2,
		RateMultiplier:         &rate,
		Status:                 StatusActive,
		Schedulable:            true,
		UpstreamCostMultiplier: &multiplier,
		GroupIDs:               []int64{9},
	}
}

func TestDuplicateAccount_SameKeyReturnsCommittedCopy(t *testing.T) {
	repo := newFakeAccountDuplicateRepo(newDuplicateSourceAccount(5))
	svc := &adminServiceImpl{accountRepo: repo}

	first, err := svc.DuplicateAccount(context.Background(), 5, "admin:1", "key-1", nil)
	require.NoError(t, err)
	second, err := svc.DuplicateAccount(context.Background(), 5, "admin:1", "key-1", nil)
	require.NoError(t, err)

	require.Equal(t, first.ID, second.ID, "retry with the same key must return the committed copy")
	require.Equal(t, 2, repo.liveCount(), "retry must not create a second row")
}

func TestDuplicateAccount_SimultaneousSameKeyCreatesOneRow(t *testing.T) {
	repo := newFakeAccountDuplicateRepo(newDuplicateSourceAccount(5))
	svc := &adminServiceImpl{accountRepo: repo}

	const attempts = 8
	ids := make([]int64, attempts)
	errs := make([]error, attempts)
	var wg sync.WaitGroup
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			copied, err := svc.DuplicateAccount(context.Background(), 5, "admin:1", "shared-key", nil)
			errs[i] = err
			if copied != nil {
				ids[i] = copied.ID
			}
		}(i)
	}
	wg.Wait()

	for i := 0; i < attempts; i++ {
		require.NoError(t, errs[i])
		require.Equal(t, ids[0], ids[i], "every simultaneous request must receive the same copy")
	}
	require.Equal(t, 2, repo.liveCount(), "source plus exactly one copy")
}

func TestDuplicateAccount_DifferentScopeIsolated(t *testing.T) {
	repo := newFakeAccountDuplicateRepo(newDuplicateSourceAccount(5))
	svc := &adminServiceImpl{accountRepo: repo}

	first, err := svc.DuplicateAccount(context.Background(), 5, "admin:1", "same-key", nil)
	require.NoError(t, err)
	second, err := svc.DuplicateAccount(context.Background(), 5, "admin:2", "same-key", nil)
	require.NoError(t, err)

	require.NotEqual(t, first.ID, second.ID, "the same key under another actor scope must create its own copy")
	require.Equal(t, 3, repo.liveCount())
}

func TestDuplicateAccount_DeletedSourceReturnsConflictForOldKey(t *testing.T) {
	repo := newFakeAccountDuplicateRepo(newDuplicateSourceAccount(5), newDuplicateSourceAccount(6))
	svc := &adminServiceImpl{accountRepo: repo}

	_, err := svc.DuplicateAccount(context.Background(), 5, "admin:1", "old-key", nil)
	require.NoError(t, err)
	repo.deleteAccount(5)

	_, err = svc.DuplicateAccount(context.Background(), 5, "admin:1", "old-key", nil)
	require.ErrorIs(t, err, ErrAccountDuplicateSourceDeleted)

	recovered, err := svc.RecoverDuplicateAccount(context.Background(), 5, "admin:1", "old-key")
	require.ErrorIs(t, err, ErrAccountDuplicateSourceDeleted)
	require.Nil(t, recovered)

	fresh, err := svc.DuplicateAccount(context.Background(), 6, "admin:1", "new-key", nil)
	require.NoError(t, err)
	require.NotNil(t, fresh)
}

func TestDuplicateAccount_CopyIsInactiveAndUnschedulableWithoutFingerprintSeed(t *testing.T) {
	source := newDuplicateSourceAccount(5)
	repo := newFakeAccountDuplicateRepo(source)
	svc := &adminServiceImpl{accountRepo: repo}

	copied, err := svc.DuplicateAccount(context.Background(), 5, "admin:1", "key-1", nil)
	require.NoError(t, err)

	require.Equal(t, StatusDisabled, copied.Status)
	require.False(t, copied.Schedulable)
	require.Equal(t, "Source (Copy)", copied.Name)
	require.Equal(t, "openai", copied.Platform)
	require.Equal(t, AccountTypeAPIKey, copied.Type)
	require.Equal(t, 3, copied.Concurrency)
	require.Equal(t, 2, copied.Priority)
	require.Nil(t, copied.GroupIDs, "group bindings are child relations and are not copied")

	require.NotContains(t, copied.Extra, "codex_fingerprint_seed", "the copy must not inherit the fingerprint seed")
	require.Equal(t, "kept", copied.Extra["label"])
	require.Equal(t, "seed-from-source", source.Extra["codex_fingerprint_seed"], "copying must not touch the source extra")

	require.NotNil(t, copied.UpstreamCostMultiplier)
	require.True(t, copied.UpstreamCostMultiplier.Equal(decimal.NewFromFloat(0.8)))
	require.NotNil(t, copied.UpstreamCostMultiplierUpdatedAt)
}

func TestDuplicateAccount_CredentialsAreDeepCopied(t *testing.T) {
	source := newDuplicateSourceAccount(5)
	repo := newFakeAccountDuplicateRepo(source)
	svc := &adminServiceImpl{accountRepo: repo}

	copied, err := svc.DuplicateAccount(context.Background(), 5, "admin:1", "key-1", nil)
	require.NoError(t, err)
	require.Equal(t, "sk-PLAIN-SECRET-VALUE", copied.Credentials["api_key"])

	source.Credentials["api_key"] = "rotated"
	require.Equal(t, "sk-PLAIN-SECRET-VALUE", copied.Credentials["api_key"], "copy must not share the source credential map")
}

func TestDuplicateAccount_UnsupportedRepositoryRejected(t *testing.T) {
	svc := &adminServiceImpl{accountRepo: &struct{ AccountRepository }{}}

	_, err := svc.DuplicateAccount(context.Background(), 5, "admin:1", "key-1", nil)
	require.ErrorIs(t, err, ErrAccountDuplicateUnsupported)
}

func TestRecoverDuplicateAccount_MissReturnsNotFound(t *testing.T) {
	repo := newFakeAccountDuplicateRepo(newDuplicateSourceAccount(5))
	svc := &adminServiceImpl{accountRepo: repo}

	_, err := svc.RecoverDuplicateAccount(context.Background(), 5, "admin:1", "never-used")
	require.ErrorIs(t, err, ErrAccountNotFound)
}

func TestDuplicateAccountName_TruncatesToColumnLimit(t *testing.T) {
	long := strings.Repeat("名", 120)
	name := duplicateAccountName(long)
	require.Equal(t, duplicateAccountMaxNameRunes, len([]rune(name)))
	require.True(t, strings.HasSuffix(name, " (Copy)"))
}
