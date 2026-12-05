//go:build unit

package repository

import (
	"context"
	"errors"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

var errAC60StopBeforeSQL = errors.New("ac60 stop before sql")

func newAC60GroupClientCapturing(t *testing.T) (*dbent.Client, **dbent.GroupMutation) {
	t.Helper()
	db, _, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })

	var captured *dbent.GroupMutation
	client.Group.Use(func(next dbent.Mutator) dbent.Mutator {
		return dbent.MutateFunc(func(ctx context.Context, m dbent.Mutation) (dbent.Value, error) {
			gm, ok := m.(*dbent.GroupMutation)
			require.True(t, ok)
			captured = gm
			return nil, errAC60StopBeforeSQL
		})
	})
	return client, &captured
}

func requireAC60FastFlags(t *testing.T, gm *dbent.GroupMutation, force, free bool) {
	t.Helper()
	require.NotNil(t, gm)
	gotForce, ok := gm.ForceOpenaiFast()
	require.True(t, ok)
	require.Equal(t, force, gotForce)
	gotFree, ok := gm.FreeOpenaiFast()
	require.True(t, ok)
	require.Equal(t, free, gotFree)
}

func TestAC60GroupFastFlagsPersistOnCreate(t *testing.T) {
	cases := map[string]struct{ force, free bool }{
		"both_off":   {},
		"force_only": {force: true},
		"free_only":  {free: true},
		"both_on":    {force: true, free: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			client, captured := newAC60GroupClientCapturing(t)
			repo := newGroupRepositoryWithSQL(client, nil)
			err := repo.Create(context.Background(), &service.Group{
				Name:            "ac60-create-" + name,
				Platform:        service.PlatformOpenAI,
				Status:          service.StatusActive,
				ForceOpenAIFast: tc.force,
				FreeOpenAIFast:  tc.free,
			})
			require.Error(t, err)
			requireAC60FastFlags(t, *captured, tc.force, tc.free)
		})
	}
}

func TestAC60GroupFastFlagsPersistOnUpdate(t *testing.T) {
	cases := map[string]struct{ force, free bool }{
		"both_off":   {},
		"force_only": {force: true},
		"free_only":  {free: true},
		"both_on":    {force: true, free: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			client, captured := newAC60GroupClientCapturing(t)
			repo := newGroupRepositoryWithSQL(client, nil)
			err := repo.Update(context.Background(), &service.Group{
				ID:              7,
				Name:            "ac60-update-" + name,
				Platform:        service.PlatformOpenAI,
				Status:          service.StatusActive,
				ForceOpenAIFast: tc.force,
				FreeOpenAIFast:  tc.free,
			})
			require.Error(t, err)
			requireAC60FastFlags(t, *captured, tc.force, tc.free)
		})
	}
}
