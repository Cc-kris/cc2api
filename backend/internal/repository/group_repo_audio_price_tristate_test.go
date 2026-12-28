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
	"github.com/Wei-Shaw/sub2api/ent/group"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestGroupRepositoryAudioPriceMutations(t *testing.T) {
	zero, rt, tts, stt := 0.0, 0.08, 12.5, 0.25
	fields := [3]string{
		group.FieldAudioRealtimePricePerMin,
		group.FieldAudioTtsPricePerMillionChars,
		group.FieldAudioSttPricePerHour,
	}

	for _, tc := range []struct {
		name   string
		create bool
		values [3]*float64
	}{
		{name: "create default null", create: true},
		{name: "create explicit zero", create: true, values: [3]*float64{&zero, &zero, &zero}},
		{name: "create positive", create: true, values: [3]*float64{&rt, &tts, &stt}},
		{name: "update clear all to null", values: [3]*float64{nil, nil, nil}},
		{name: "update set all zero", values: [3]*float64{&zero, &zero, &zero}},
		{name: "update set all positive", values: [3]*float64{&rt, &tts, &stt}},
		{name: "update mixed clear zero positive", values: [3]*float64{nil, &zero, &stt}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, _, err := sqlmock.New()
			require.NoError(t, err)
			client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
			t.Cleanup(func() { _ = client.Close() })

			// Inspect Ent's exact Set/Clear mutations before SQL execution.
			stop := errors.New("captured audio price group mutation")
			var mutation *dbent.GroupMutation
			client.Group.Use(func(dbent.Mutator) dbent.Mutator {
				return dbent.MutateFunc(func(_ context.Context, m dbent.Mutation) (dbent.Value, error) {
					var ok bool
					mutation, ok = m.(*dbent.GroupMutation)
					require.True(t, ok)
					return nil, stop
				})
			})

			repo := newGroupRepositoryWithSQL(client, nil)
			g := &service.Group{
				ID:                           7,
				Name:                         "grok-voice",
				Platform:                     service.PlatformGrok,
				Status:                       service.StatusActive,
				AudioRealtimePricePerMin:     tc.values[0],
				AudioTTSPricePerMillionChars: tc.values[1],
				AudioSTTPricePerHour:         tc.values[2],
			}
			if tc.create {
				err = repo.Create(context.Background(), g)
			} else {
				err = repo.Update(context.Background(), g)
			}
			require.ErrorIs(t, err, stop)
			require.NotNil(t, mutation)

			for i, field := range fields {
				value, set := mutation.Field(field)
				want := tc.values[i]
				require.Equal(t, want != nil, set, "set %s", field)
				require.Equal(t, !tc.create && want == nil, mutation.FieldCleared(field), "clear %s", field)
				if set {
					require.Equal(t, *want, value, field)
				}
			}
		})
	}
}
