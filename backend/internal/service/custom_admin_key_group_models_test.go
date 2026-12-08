//go:build unit

package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

type scopedGroupModelsRepo struct {
	GroupRepository
	config GroupModelsListConfig
	writes int
	err    error
}

func (r *scopedGroupModelsRepo) ScopedAdminUpdateGroupModels(_ context.Context, id int64, cfg GroupModelsListConfig) (*Group, error) {
	r.writes++
	r.config = cfg
	return &Group{ID: id, ModelsListConfig: cfg}, r.err
}

func TestScopedAdminGroupModelsNormalizeAndInvalidateOnlyOnSuccess(t *testing.T) {
	repo := &scopedGroupModelsRepo{}
	cache := &authCacheInvalidatorStub{}
	s := &adminServiceImpl{groupRepo: repo, authCacheInvalidator: cache}
	cfg := GroupModelsListConfig{Enabled: true, Models: []string{" second ", "first", "second"}}
	g, err := s.ScopedAdminUpdateGroupModels(context.Background(), 2, cfg)
	require.NoError(t, err)
	require.Equal(t, []string{"second", "first"}, g.ModelsListConfig.Models)
	require.Equal(t, []int64{2}, cache.groupIDs)
	repo.err = errors.New("提交失败")
	_, err = s.ScopedAdminUpdateGroupModels(context.Background(), 3, cfg)
	require.Error(t, err)
	require.Equal(t, []int64{2}, cache.groupIDs, "仓储失败不得提前清理缓存")
	repo.err = nil
	writes := repo.writes
	for _, models := range [][]string{{""}, {"   "}, {strings.Repeat("x", 513)}, make([]string, 1025)} {
		_, err = s.ScopedAdminUpdateGroupModels(context.Background(), 2, GroupModelsListConfig{Models: models})
		require.Error(t, err)
	}
	require.Equal(t, writes, repo.writes, "无效模型必须在写库前拒绝")
}
