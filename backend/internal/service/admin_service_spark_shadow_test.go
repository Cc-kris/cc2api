//go:build unit

package service

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/stretchr/testify/require"
)

// sparkShadowRepoStub 是 AccountRepository 的内存测试桩，
// 专为 CreateShadow 单元测试设计。
// 嵌入 mockAccountRepoForGemini（由 gemini_multiplatform_test.go 提供所有 stub 方法），
// 并覆盖测试所需的核心方法。
type sparkShadowRepoStub struct {
	mockAccountRepoForGemini
	nextID   int64
	accounts map[int64]*Account
	groupsOf map[int64][]int64 // accountID → []groupIDs
}

func newSparkShadowRepoStub() *sparkShadowRepoStub {
	return &sparkShadowRepoStub{
		nextID:   0,
		accounts: make(map[int64]*Account),
		groupsOf: make(map[int64][]int64),
		mockAccountRepoForGemini: mockAccountRepoForGemini{
			accountsByID: make(map[int64]*Account),
		},
	}
}

func (s *sparkShadowRepoStub) Create(_ context.Context, account *Account) error {
	s.nextID++
	account.ID = s.nextID
	cp := *account
	s.accounts[account.ID] = &cp
	s.mockAccountRepoForGemini.accountsByID[account.ID] = &cp
	return nil
}

func (s *sparkShadowRepoStub) GetByID(_ context.Context, id int64) (*Account, error) {
	acc, ok := s.accounts[id]
	if !ok {
		return nil, ErrAccountNotFound
	}
	return acc, nil
}

func (s *sparkShadowRepoStub) ListShadowsByParent(_ context.Context, parentID int64) ([]*Account, error) {
	var result []*Account
	for _, acc := range s.accounts {
		if acc.ParentAccountID != nil && *acc.ParentAccountID == parentID && acc.QuotaDimension == QuotaDimensionSpark {
			cp := *acc
			result = append(result, &cp)
		}
	}
	return result, nil
}

func (s *sparkShadowRepoStub) BindGroups(_ context.Context, accountID int64, groupIDs []int64) error {
	s.groupsOf[accountID] = append(s.groupsOf[accountID], groupIDs...)
	return nil
}

func (s *sparkShadowRepoStub) ListSchedulableByGroupID(_ context.Context, groupID int64) ([]Account, error) {
	var result []Account
	for accID, groups := range s.groupsOf {
		for _, gid := range groups {
			if gid == groupID {
				if acc, ok := s.accounts[accID]; ok {
					result = append(result, *acc)
				}
				break
			}
		}
	}
	return result, nil
}

// stub methods for AccountRepository interface
func (s *sparkShadowRepoStub) ExistsByID(_ context.Context, id int64) (bool, error) {
	_, ok := s.accounts[id]
	return ok, nil
}

func (s *sparkShadowRepoStub) Update(_ context.Context, account *Account) error {
	if _, ok := s.accounts[account.ID]; !ok {
		return ErrAccountNotFound
	}
	cp := *account
	s.accounts[account.ID] = &cp
	s.mockAccountRepoForGemini.accountsByID[account.ID] = &cp
	return nil
}

func (s *sparkShadowRepoStub) Delete(_ context.Context, id int64) error {
	delete(s.accounts, id)
	delete(s.mockAccountRepoForGemini.accountsByID, id)
	return nil
}

func (s *sparkShadowRepoStub) BatchUpdateLastUsed(_ context.Context, _ map[int64]time.Time) error {
	return nil
}

func (s *sparkShadowRepoStub) ListByGroup(_ context.Context, _ int64) ([]Account, error) {
	return nil, nil
}

func (s *sparkShadowRepoStub) ListWithFilters(_ context.Context, _ pagination.PaginationParams, _, _, _, _ string, _ int64, _ string) ([]Account, *pagination.PaginationResult, error) {
	return nil, nil, nil
}

// TestCreateShadow tests basic shadow account creation.
func TestCreateShadow(t *testing.T) {
	ctx := context.Background()
	repo := newSparkShadowRepoStub()
	svc := &adminServiceImpl{accountRepo: repo}

	proxyID := int64(7)
	parent := &Account{
		Name:     "p",
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Status:   StatusActive,
		ProxyID:  &proxyID,
		Credentials: map[string]any{
			"refresh_token":      "RT",
			"chatgpt_account_id": "org-x",
		},
	}
	require.NoError(t, repo.Create(ctx, parent))

	// Test 1: basic creation
	shadow, err := svc.CreateShadow(ctx, parent.ID, ShadowOptions{Name: "p-spark", Priority: 50})
	require.NoError(t, err)
	require.NotNil(t, shadow)
	require.Equal(t, parent.ID, *shadow.ParentAccountID)
	require.Equal(t, QuotaDimensionSpark, shadow.QuotaDimension)
	require.Equal(t, defaultSparkShadowModelMapping(), shadow.Credentials["model_mapping"],
		"shadow defaults to spark identity mapping")
	require.Nil(t, shadow.Credentials["refresh_token"], "shadow must not hold auth tokens")
	require.Nil(t, shadow.Credentials["access_token"], "shadow must not hold auth tokens")
	require.Equal(t, parent.ProxyID, shadow.ProxyID)

	// Test 2: one-parent-one-shadow — second creation should fail
	_, err = svc.CreateShadow(ctx, parent.ID, ShadowOptions{Name: "dup"})
	require.Error(t, err)
}

// TestCreateShadow_BindGroups tests that shadow account inherits group bindings.
func TestCreateShadow_BindGroups(t *testing.T) {
	ctx := context.Background()
	repo := newSparkShadowRepoStub()
	svc := &adminServiceImpl{accountRepo: repo}

	parent := &Account{
		Name:     "parent",
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Status:   StatusActive,
		Credentials: map[string]any{
			"chatgpt_account_id": "org-y",
		},
	}
	require.NoError(t, repo.Create(ctx, parent))

	const testGroupID = int64(42)
	shadow, err := svc.CreateShadow(ctx, parent.ID, ShadowOptions{
		Name:     "p-spark",
		GroupIDs: []int64{testGroupID},
	})
	require.NoError(t, err)
	require.NotNil(t, shadow)
	require.Equal(t, []int64{testGroupID}, shadow.GroupIDs, "CreateShadow should backfill GroupIDs")

	accounts, err := repo.ListSchedulableByGroupID(ctx, testGroupID)
	require.NoError(t, err)
	require.Len(t, accounts, 1)
	require.Equal(t, shadow.ID, accounts[0].ID)
}

// TestCreateShadow_InheritsParentConcurrency tests concurrency inheritance
func TestCreateShadow_InheritsParentConcurrency(t *testing.T) {
	ctx := context.Background()
	repo := newSparkShadowRepoStub()
	svc := &adminServiceImpl{accountRepo: repo}
	parent := &Account{
		Name: "conc-parent", Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Status: StatusActive, Concurrency: 3,
		Credentials: map[string]any{"chatgpt_account_id": "org-c"},
	}
	require.NoError(t, repo.Create(ctx, parent))

	shadow, err := svc.CreateShadow(ctx, parent.ID, ShadowOptions{Name: "conc-shadow"})
	require.NoError(t, err)
	require.Equal(t, 3, shadow.Concurrency, "unspecified concurrency should inherit parent")
}

// TestCreateShadow_InheritsParentPriorityWhenOmitted tests priority inheritance
func TestCreateShadow_InheritsParentPriorityWhenOmitted(t *testing.T) {
	ctx := context.Background()
	repo := newSparkShadowRepoStub()
	svc := &adminServiceImpl{accountRepo: repo}
	parent := &Account{
		Name: "prio-parent", Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Status: StatusActive, Priority: 30,
		Credentials: map[string]any{"chatgpt_account_id": "org-p"},
	}
	require.NoError(t, repo.Create(ctx, parent))

	shadow, err := svc.CreateShadow(ctx, parent.ID, ShadowOptions{Name: "prio-shadow"})
	require.NoError(t, err)
	require.Equal(t, 30, shadow.Priority, "unspecified priority should inherit parent")
}

// TestPersistAccountCredentials_SkipsShadow verifies shadow credentials are never persisted
func TestPersistAccountCredentials_SkipsShadow(t *testing.T) {
	ctx := context.Background()
	repo := newSparkShadowRepoStub()
	parentID := int64(1)
	shadow := &Account{
		Name: "shadow", Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Status: StatusActive, Credentials: map[string]any{},
		ParentAccountID: &parentID, QuotaDimension: QuotaDimensionSpark,
	}
	require.NoError(t, repo.Create(ctx, shadow))

	err := persistAccountCredentials(ctx, repo, shadow, map[string]any{"access_token": "LEAK", "refresh_token": "LEAK"})
	require.NoError(t, err)
	require.Empty(t, shadow.Credentials, "shadow credentials must not be written")
	require.Empty(t, repo.accounts[shadow.ID].Credentials, "shadow credentials must not persist in repo")
}

// TestResolveCredentialAccount_RejectsParentShadow verifies fail-closed on malformed shadow chains
func TestResolveCredentialAccount_RejectsParentShadow(t *testing.T) {
	ctx := context.Background()
	repo := newSparkShadowRepoStub()

	grandparent := &Account{
		Name: "gp", Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive,
		Credentials: map[string]any{"refresh_token": "RT"},
	}
	require.NoError(t, repo.Create(ctx, grandparent))
	parentShadow := &Account{
		Name: "parent-shadow", Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive,
		Credentials: map[string]any{}, ParentAccountID: &grandparent.ID, QuotaDimension: QuotaDimensionSpark,
	}
	require.NoError(t, repo.Create(ctx, parentShadow))
	child := &Account{
		Name: "child-shadow", Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive,
		Credentials: map[string]any{}, ParentAccountID: &parentShadow.ID, QuotaDimension: QuotaDimensionSpark,
	}
	require.NoError(t, repo.Create(ctx, child))

	_, err := resolveCredentialAccount(ctx, repo, child)
	require.Error(t, err, "credential resolution must fail when parent is a shadow")
}

// TestPersistOpenAI429PlanType_SkipsShadow verifies shadow plan_type is never written
func TestPersistOpenAI429PlanType_SkipsShadow(t *testing.T) {
	ctx := context.Background()
	body := []byte(`{"error":{"type":"usage_limit_reached","plan_type":"pro"}}`)
	parentID := int64(1)

	repo := newSparkShadowRepoStub()
	shadow := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{}, ParentAccountID: &parentID}
	persistOpenAI429PlanType(ctx, repo, shadow, body)
	require.Empty(t, shadow.Credentials, "shadow must not receive plan_type")
}

// updateExtraSpyRepo records UpdateExtra calls for verification
type updateExtraSpyRepo struct {
	*sparkShadowRepoStub
	updateExtraCalled bool
}

func (r *updateExtraSpyRepo) UpdateExtra(_ context.Context, _ int64, _ map[string]any) error {
	r.updateExtraCalled = true
	return nil
}

// TestPersistOpenAICodexSnapshot_SkipsShadow verifies shadow codex_* snapshot is never written
func TestPersistOpenAICodexSnapshot_SkipsShadow(t *testing.T) {
	headers := http.Header{}
	headers.Set("x-codex-primary-used-percent", "50")
	parentID := int64(1)

	spy := &updateExtraSpyRepo{sparkShadowRepoStub: newSparkShadowRepoStub()}
	s := &RateLimitService{accountRepo: spy}
	shadow := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth, ParentAccountID: &parentID}
	s.persistOpenAICodexSnapshot(context.Background(), shadow, headers)
	require.False(t, spy.updateExtraCalled, "shadow must not receive codex_* snapshot")
}

// TestResetAccountQuota_RejectsShadow verifies shadow quota reset returns 400
func TestResetAccountQuota_RejectsShadow(t *testing.T) {
	ctx := context.Background()
	repo := newSparkShadowRepoStub()
	svc := &adminServiceImpl{accountRepo: repo}
	parent := &Account{
		Name: "rq-parent", Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive,
		Credentials: map[string]any{"chatgpt_account_id": "o"},
	}
	require.NoError(t, repo.Create(ctx, parent))
	shadow, err := svc.CreateShadow(ctx, parent.ID, ShadowOptions{Name: "rq-shadow"})
	require.NoError(t, err)

	err = svc.ResetAccountQuota(ctx, shadow.ID)
	require.Error(t, err)
	require.Equal(t, http.StatusBadRequest, infraerrors.Code(err), "shadow reset-quota must return 400")

	require.NoError(t, svc.ResetAccountQuota(ctx, parent.ID), "parent reset-quota must succeed")
}
