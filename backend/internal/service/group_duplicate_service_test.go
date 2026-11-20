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
	svc := NewGroupService(repo, nil)

	first, err := svc.DuplicateGroup(context.Background(), 7, "admin:1", "key-1")
	require.NoError(t, err)
	require.EqualValues(t, 2, first.ActiveAccountCount)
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
