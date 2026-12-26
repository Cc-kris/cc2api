package service

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

// fakeDuplicateRepo embeds GroupRepository so only the methods used by
// DuplicateGroup need implementations. Calling any other method panics.
type fakeDuplicateRepo struct {
	GroupRepository
	source    *Group
	names     map[string]bool
	byOpID    map[string]*Group
	createErr error
	created   []*Group
}

func (f *fakeDuplicateRepo) GetByID(_ context.Context, id int64) (*Group, error) {
	if f.source != nil && f.source.ID == id {
		return f.source, nil
	}
	for _, group := range f.created {
		if group.ID == id {
			hydrated := *group
			hydrated.ActiveAccountCount = 2
			return &hydrated, nil
		}
	}
	return nil, ErrGroupNotFound
}

func (f *fakeDuplicateRepo) ExistsByName(_ context.Context, name string) (bool, error) {
	return f.names[name], nil
}

func (f *fakeDuplicateRepo) FindByDuplicateOperationID(_ context.Context, opID string) (*Group, error) {
	return f.byOpID[opID], nil
}

func (f *fakeDuplicateRepo) CreateFromSource(_ context.Context, g *Group, sourceID int64) error {
	if f.createErr != nil {
		return f.createErr
	}
	g.ID = int64(100 + len(f.created))
	f.names[g.Name] = true
	if g.DuplicateOperationID != "" {
		f.byOpID[g.DuplicateOperationID] = g
	}
	f.created = append(f.created, g)
	return nil
}

func newFakeDuplicateRepo() *fakeDuplicateRepo {
	return &fakeDuplicateRepo{
		source: &Group{ID: 7, Name: "Source", Platform: "openai", Status: "active"},
		names:  map[string]bool{"Source": true},
		byOpID: map[string]*Group{},
	}
}

func TestDuplicateGroupCreatesInactiveCopyWithOperationID(t *testing.T) {
	repo := newFakeDuplicateRepo()
	svc := NewGroupService(repo, nil)

	dup, err := svc.DuplicateGroup(context.Background(), 7, "admin:1", "key-1")
	require.NoError(t, err)
	require.Equal(t, "Source (Copy)", dup.Name)
	require.Equal(t, duplicateGroupInactiveStatus, dup.Status)
	require.Equal(t, duplicateGroupOperationID(7, "admin:1", "key-1"), dup.DuplicateOperationID)
	require.Len(t, repo.created, 1)
}

func TestDuplicateGroupRetryWithSameKeyReturnsCommittedCopy(t *testing.T) {
	repo := newFakeDuplicateRepo()
	repo.source.FailoverOnAnyError = true
	repo.source.LongContextPricingEnabled = true
	repo.source.ModelPricing = map[string]GroupModelPricing{
		"gpt-5": {Input: "1.25", Output: "2.5", Intervals: []GroupPricingInterval{{MinTokens: 128, Input: "0.9"}}},
	}
	repo.source.ModelAllowlist = map[string][]string{GroupModelAllowlistPatternsKey: {"gpt-4*", "gpt-5*"}}
	repo.source.I18n = GroupI18n{
		"en": {"name": "EN name", "description": "EN desc"},
		"zh": {"name": "中文名称", "description": "中文描述"},
	}
	repo.source.ProfitControlEnabled = true
	repo.source.ProfitMinMargin = 0.2
	repo.source.ProfitSafetyBuffer = 0.05
	svc := NewGroupService(repo, nil)

	first, err := svc.DuplicateGroup(context.Background(), 7, "admin:1", "key-1")
	require.NoError(t, err)
	require.EqualValues(t, 2, first.ActiveAccountCount)
	require.Equal(t, duplicateGroupInactiveStatus, first.Status)
	require.True(t, first.FailoverOnAnyError)
	require.True(t, first.LongContextPricingEnabled)
	require.Equal(t, repo.source.ModelPricing, first.ModelPricing)
	require.Equal(t, repo.source.ModelAllowlist, first.ModelAllowlist)
	require.Equal(t, repo.source.I18n, first.I18n)
	require.Equal(t, repo.source.ProfitControlEnabled, first.ProfitControlEnabled)
	require.Equal(t, repo.source.ProfitMinMargin, first.ProfitMinMargin)
	require.Equal(t, repo.source.ProfitSafetyBuffer, first.ProfitSafetyBuffer)
	require.Equal(t, repo.source.FailoverOnAnyError, repo.created[0].FailoverOnAnyError)
	require.Equal(t, repo.source.LongContextPricingEnabled, repo.created[0].LongContextPricingEnabled)
	require.Equal(t, repo.source.ModelPricing, repo.created[0].ModelPricing)
	require.Equal(t, repo.source.ModelAllowlist, repo.created[0].ModelAllowlist)
	require.Equal(t, repo.source.I18n, repo.created[0].I18n)
	require.Equal(t, repo.source.ProfitControlEnabled, repo.created[0].ProfitControlEnabled)
	require.Equal(t, repo.source.ProfitMinMargin, repo.created[0].ProfitMinMargin)
	require.Equal(t, repo.source.ProfitSafetyBuffer, repo.created[0].ProfitSafetyBuffer)
	repo.source = nil // Replay must recover before trying to load the source.
	second, err := svc.DuplicateGroup(context.Background(), 7, "admin:1", "key-1")
	require.NoError(t, err)

	require.Equal(t, first, second)
	require.Len(t, repo.created, 1, "retry must not create a second copy")
}

func TestDuplicateGroupNumbersAroundExistingNames(t *testing.T) {
	repo := newFakeDuplicateRepo()
	repo.names["Source (Copy)"] = true
	svc := NewGroupService(repo, nil)

	dup, err := svc.DuplicateGroup(context.Background(), 7, "admin:1", "")
	require.NoError(t, err)
	require.Equal(t, "Source (Copy 2)", dup.Name)
	require.Empty(t, dup.DuplicateOperationID, "empty key must not derive an operation ID")
}

func TestDuplicateGroupPropagatesCreateErrorWithoutCopy(t *testing.T) {
	repo := newFakeDuplicateRepo()
	boom := errors.New("tx failed")
	repo.createErr = boom
	svc := NewGroupService(repo, nil)

	dup, err := svc.DuplicateGroup(context.Background(), 7, "admin:1", "key-1")
	require.ErrorIs(t, err, boom)
	require.Nil(t, dup)
	require.Empty(t, repo.created)
}

func TestDuplicateGroupRejectsRepositoryWithoutDuplicateSupport(t *testing.T) {
	svc := NewGroupService(&fakeGroupRepoNoDuplicate{}, nil)

	_, err := svc.DuplicateGroup(context.Background(), 7, "admin:1", "key-1")
	require.ErrorIs(t, err, ErrGroupDuplicateUnsupported)
}

// fakeGroupRepoNoDuplicate satisfies GroupRepository through embedding but not
// groupDuplicateRepository.
type fakeGroupRepoNoDuplicate struct {
	GroupRepository
}
