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

func TestGroupRepositoryLimitMutations(t *testing.T) {
	zero, daily, weekly, monthly := 0.0, 1.25, 8.0, 30.5
	all := service.GroupLimitMask{Daily: true, Weekly: true, Monthly: true}
	fields := [3]string{group.FieldDailyLimitUsd, group.FieldWeeklyLimitUsd, group.FieldMonthlyLimitUsd}
	for _, tc := range []struct {
		name   string
		create bool
		mask   service.GroupLimitMask
		values [3]*float64
	}{
		{name: "create unlimited", create: true},
		{name: "create zero", create: true, values: [3]*float64{&zero, &zero, &zero}},
		{name: "create positive", create: true, values: [3]*float64{&daily, &weekly, &monthly}},
		{name: "update omitted", values: [3]*float64{&daily, &weekly, &monthly}},
		{name: "update null or normalized negative", mask: all},
		{name: "update zero", mask: all, values: [3]*float64{&zero, &zero, &zero}},
		{name: "update positive", mask: all, values: [3]*float64{&daily, &weekly, &monthly}},
		{name: "clear daily only", mask: service.GroupLimitMask{Daily: true}, values: [3]*float64{nil, &weekly, &monthly}},
		{name: "zero weekly only", mask: service.GroupLimitMask{Weekly: true}, values: [3]*float64{&daily, &zero, nil}},
		{name: "set monthly only", mask: service.GroupLimitMask{Monthly: true}, values: [3]*float64{nil, &weekly, &monthly}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, _, err := sqlmock.New()
			require.NoError(t, err)
			client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
			t.Cleanup(func() { _ = client.Close() })
			// Inspect Ent's exact set/clear operations before executing SQL or the outbox.
			stop := errors.New("captured group mutation")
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
			g := &service.Group{ID: 7, Name: "g", Platform: service.PlatformAnthropic, Status: service.StatusActive,
				DailyLimitUSD: tc.values[0], WeeklyLimitUSD: tc.values[1], MonthlyLimitUSD: tc.values[2]}
			if tc.create {
				err = repo.Create(context.Background(), g)
			} else {
				err = repo.UpdateWithLimitMask(context.Background(), g, tc.mask)
			}
			require.ErrorIs(t, err, stop)
			require.NotNil(t, mutation)
			selected := [3]bool{tc.mask.Daily, tc.mask.Weekly, tc.mask.Monthly}
			for i, field := range fields {
				value, set := mutation.Field(field)
				want := tc.values[i]
				require.Equal(t, (tc.create || selected[i]) && want != nil, set, "set %s", field)
				require.Equal(t, !tc.create && selected[i] && want == nil, mutation.FieldCleared(field), "clear %s", field)
				if set {
					require.Equal(t, *want, value, field)
				}
			}
		})
	}
}
