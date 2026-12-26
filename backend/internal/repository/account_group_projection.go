package repository

import (
	"context"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	dbaccountgroup "github.com/Wei-Shaw/sub2api/ent/accountgroup"
	dbgroup "github.com/Wei-Shaw/sub2api/ent/group"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

func (r *accountRepository) loadBasicAccountGroupRefs(ctx context.Context, accountIDs []int64) (map[int64][]*service.Group, map[int64][]int64, error) {
	groups := make(map[int64][]*service.Group)
	ids := make(map[int64][]int64)
	if len(accountIDs) == 0 {
		return groups, ids, nil
	}
	rows, err := clientFromContext(ctx, r.client).AccountGroup.Query().
		Where(dbaccountgroup.AccountIDIn(accountIDs...)).
		WithGroup(func(q *dbent.GroupQuery) {
			q.Where(dbgroup.DeletedAtIsNil(), dbgroup.PlatformNEQ(service.PlatformComposite)).
				Select(dbgroup.FieldID, dbgroup.FieldName, dbgroup.FieldPlatform)
		}).
		Order(dbaccountgroup.ByAccountID(), dbaccountgroup.ByPriority()).All(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, row := range rows {
		if g := row.Edges.Group; g != nil {
			groups[row.AccountID] = append(groups[row.AccountID], &service.Group{ID: g.ID, Name: g.Name, Platform: g.Platform})
			ids[row.AccountID] = append(ids[row.AccountID], g.ID)
		}
	}
	return groups, ids, nil
}
