//go:build unit

package service

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

type batchDeleteRepo struct {
	AccountRepository
	lookup func(context.Context, []int64) ([]*Account, error)
	delete func(context.Context, int64) error
}

func (r *batchDeleteRepo) GetByIDs(ctx context.Context, ids []int64) ([]*Account, error) {
	return r.lookup(ctx, ids)
}
func (r *batchDeleteRepo) Delete(ctx context.Context, id int64) error { return r.delete(ctx, id) }
func batchDeleteAccounts(ids []int64) []*Account {
	out := make([]*Account, 0, len(ids))
	for _, id := range ids {
		out = append(out, &Account{ID: id})
	}
	return out
}
func batchDeleteIDs(n int) []int64 {
	ids := make([]int64, n)
	for i := range ids {
		ids[i] = int64(i + 1)
	}
	return ids
}

func TestAccountBatchDeletePreflight(t *testing.T) {
	for _, tc := range []struct {
		name      string
		ids       []int64
		ctx       context.Context
		missing   bool
		lookupErr error
		code      int
	}{
		{name: "empty", code: 400},
		{name: "invalid ID", ids: []int64{1, 0}, code: 400},
		{name: "5001 rejects without truncation", ids: batchDeleteIDs(5001), code: 400},
		{name: "missing or soft-deleted target", ids: []int64{1, 2}, missing: true, code: 404},
		{name: "lookup failure", ids: []int64{1, 2}, lookupErr: errors.New("lookup failed"), code: 500},
		{name: "restricted even with accounts permissions", ids: []int64{1, 2}, ctx: adminaccess.WithPrincipal(context.Background(), &adminaccess.Principal{Policy: adminaccess.Policy{Rules: []adminaccess.Rule{{Permissions: []string{"accounts.read", "accounts.write"}, AllGroups: true, AccountTypes: []string{"oauth", "apikey"}}}}}), code: 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var writes atomic.Int32
			repo := &batchDeleteRepo{
				lookup: func(_ context.Context, ids []int64) ([]*Account, error) {
					require.Zero(t, writes.Load())
					if tc.missing {
						return batchDeleteAccounts(ids[:1]), nil
					}
					return batchDeleteAccounts(ids), tc.lookupErr
				},
				delete: func(context.Context, int64) error { writes.Add(1); return nil },
			}
			ctx := tc.ctx
			if ctx == nil {
				ctx = context.Background()
			}
			result, err := (&adminServiceImpl{accountRepo: repo}).BatchDeleteAccounts(ctx, tc.ids)
			require.Nil(t, result)
			require.Error(t, err)
			require.Equal(t, tc.code, infraerrors.Code(err))
			require.Zero(t, writes.Load())
		})
	}
}

func TestAccountBatchDeleteConcurrency(t *testing.T) {
	var active, peak, writes atomic.Int32
	entered := make(chan struct{}, 4)
	release := make(chan struct{})
	repo := &batchDeleteRepo{
		lookup: func(_ context.Context, ids []int64) ([]*Account, error) {
			require.Zero(t, writes.Load())
			require.Len(t, ids, 401)
			return batchDeleteAccounts(ids), nil
		},
		delete: func(_ context.Context, id int64) error {
			writes.Add(1)
			n := active.Add(1)
			defer active.Add(-1)
			for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
			}
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
			if id == 101 {
				return errors.New("secret database internals")
			}
			return nil
		},
	}
	done := make(chan *AccountBatchDeleteResult, 1)
	go func() {
		result, err := (&adminServiceImpl{accountRepo: repo}).BatchDeleteAccounts(context.Background(), append(batchDeleteIDs(401), 1, 101))
		if err != nil {
			done <- nil
			return
		}
		done <- result
	}()
	for range 4 {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			close(release)
			t.Fatal("four workers did not start")
		}
	}
	require.Equal(t, int32(4), peak.Load())
	close(release)
	var result *AccountBatchDeleteResult
	select {
	case result = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("deletion stalled")
	}
	require.NotNil(t, result)
	require.Equal(t, int32(4), peak.Load())
	require.Equal(t, int32(401), writes.Load())
	require.Len(t, result.SucceededIDs, 400)
	require.Equal(t, []int64{101}, result.FailedIDs)
	require.NotContains(t, result.FailedReasons[101], "secret")
	require.Equal(t, int64(1), result.SucceededIDs[0])
	require.Equal(t, int64(401), result.SucceededIDs[399])
}

func TestAccountBatchDeleteLimitAndCancellation(t *testing.T) {
	var writes atomic.Int32
	repo := &batchDeleteRepo{
		lookup: func(_ context.Context, ids []int64) ([]*Account, error) { return batchDeleteAccounts(ids), nil },
		delete: func(context.Context, int64) error { writes.Add(1); return nil },
	}
	full := adminaccess.WithPrincipal(context.Background(), &adminaccess.Principal{Policy: adminaccess.Policy{FullAccess: true}})
	result, err := (&adminServiceImpl{accountRepo: repo}).BatchDeleteAccounts(full, append(batchDeleteIDs(5000), 1))
	require.NoError(t, err)
	require.Len(t, result.SucceededIDs, 5000)
	require.Empty(t, result.FailedIDs)
	require.Equal(t, int32(5000), writes.Load())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	writes.Store(0)
	result, err = (&adminServiceImpl{accountRepo: repo}).BatchDeleteAccounts(ctx, []int64{1, 2})
	require.NoError(t, err)
	require.Empty(t, result.SucceededIDs)
	require.Equal(t, []int64{1, 2}, result.FailedIDs)
	require.Zero(t, writes.Load())
}
