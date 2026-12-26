//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestAdminService_CreateGroupLimitTriState(t *testing.T) {
	for _, tc := range []struct {
		name        string
		value, want *float64
	}{
		{"omitted or null", nil, nil}, {"negative", ptrFloat64(-1), nil},
		{"zero", ptrFloat64(0), ptrFloat64(0)}, {"positive", ptrFloat64(12.5), ptrFloat64(12.5)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &groupRepoStubForAdmin{}
			svc := &adminServiceImpl{groupRepo: repo}
			_, err := svc.CreateGroup(context.Background(), &CreateGroupInput{
				Name: "g", RateMultiplier: 1,
				DailyLimitUSD: tc.value, WeeklyLimitUSD: tc.value, MonthlyLimitUSD: tc.value,
			})
			require.NoError(t, err)
			require.NotNil(t, repo.created)
			require.Equal(t, tc.want, repo.created.DailyLimitUSD)
			require.Equal(t, tc.want, repo.created.WeeklyLimitUSD)
			require.Equal(t, tc.want, repo.created.MonthlyLimitUSD)
		})
	}
}

type groupLimitRepoStub struct {
	groupRepoStubForAdmin
	mask GroupLimitMask
}

func (r *groupLimitRepoStub) UpdateWithLimitMask(ctx context.Context, g *Group, mask GroupLimitMask) error {
	r.mask = mask
	return r.Update(ctx, g)
}

func groupWithExistingLimits() *Group {
	return &Group{
		ID: 1, Name: "g", Platform: PlatformAnthropic, Status: StatusActive,
		DailyLimitUSD: ptrFloat64(10), WeeklyLimitUSD: ptrFloat64(20), MonthlyLimitUSD: ptrFloat64(30),
	}
}

func TestAdminService_UpdateGroupLimitTriStateAndPartialUpdates(t *testing.T) {
	for i, field := range []string{"daily", "weekly", "monthly"} {
		for _, tc := range []struct {
			name        string
			provided    bool
			value, want *float64
		}{
			{"omitted", false, nil, nil}, {"null", true, nil, nil}, {"negative", true, ptrFloat64(-3), nil},
			{"zero", true, ptrFloat64(0), ptrFloat64(0)}, {"positive", true, ptrFloat64(12.5), ptrFloat64(12.5)},
			{"legacy pointer", false, ptrFloat64(7), ptrFloat64(7)},
		} {
			t.Run(field+"/"+tc.name, func(t *testing.T) {
				repo := &groupLimitRepoStub{}
				repo.getByID = groupWithExistingLimits()
				svc := &adminServiceImpl{groupRepo: repo}
				input := &UpdateGroupInput{}
				switch field {
				case "daily":
					input.DailyLimitUSD, input.DailyLimitUSDProvided = tc.value, tc.provided
				case "weekly":
					input.WeeklyLimitUSD, input.WeeklyLimitUSDProvided = tc.value, tc.provided
				case "monthly":
					input.MonthlyLimitUSD, input.MonthlyLimitUSDProvided = tc.value, tc.provided
				}
				_, err := svc.UpdateGroup(context.Background(), 1, input)
				require.NoError(t, err)
				require.NotNil(t, repo.updated)
				want := [3]*float64{ptrFloat64(10), ptrFloat64(20), ptrFloat64(30)}
				var writes [3]bool
				if tc.provided || tc.value != nil {
					want[i], writes[i] = tc.want, true
				}
				require.Equal(t, want, [3]*float64{repo.updated.DailyLimitUSD, repo.updated.WeeklyLimitUSD, repo.updated.MonthlyLimitUSD})
				require.Equal(t, writes, [3]bool{repo.mask.Daily, repo.mask.Weekly, repo.mask.Monthly})
			})
		}
	}
}

func TestAdminService_UpdateGroupLimitCanSetZeroThenClear(t *testing.T) {
	repo := &groupRepoStubForAdmin{getByID: groupWithExistingLimits()}
	svc := &adminServiceImpl{groupRepo: repo}
	for _, value := range []*float64{ptrFloat64(0), nil} {
		group, err := svc.UpdateGroup(context.Background(), 1, &UpdateGroupInput{DailyLimitUSD: value, DailyLimitUSDProvided: true})
		require.NoError(t, err)
		require.Equal(t, value, group.DailyLimitUSD)
		require.Equal(t, ptrFloat64(20), group.WeeklyLimitUSD)
		require.Equal(t, ptrFloat64(30), group.MonthlyLimitUSD)
	}
}

func TestGroupLimitZeroBlocksUsageAndReportsExhausted(t *testing.T) {
	zero := ptrFloat64(0)
	now := time.Now()
	sub := &UserSubscription{DailyWindowStart: &now, WeeklyWindowStart: &now, MonthlyWindowStart: &now}
	svc := &SubscriptionService{}
	for _, tc := range []struct {
		name  string
		group Group
		want  error
	}{
		{"unlimited", Group{}, nil},
		{"daily", Group{DailyLimitUSD: zero}, ErrDailyLimitExceeded},
		{"weekly", Group{WeeklyLimitUSD: zero}, ErrWeeklyLimitExceeded},
		{"monthly", Group{MonthlyLimitUSD: zero}, ErrMonthlyLimitExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fresh := &UserSubscription{Status: SubscriptionStatusActive, ExpiresAt: now.Add(time.Hour)}
			_, err := svc.ValidateAndCheckLimits(fresh, &tc.group)
			require.ErrorIs(t, err, tc.want, "precheck before first window activation")
			for _, cost := range []float64{0, 0.01} {
				require.ErrorIs(t, svc.CheckUsageLimits(context.Background(), sub, &tc.group, cost), tc.want)
			}
		})
	}
	progress := svc.calculateProgress(sub, &Group{DailyLimitUSD: zero, WeeklyLimitUSD: zero, MonthlyLimitUSD: zero})
	for _, window := range []*UsageWindowProgress{progress.Daily, progress.Weekly, progress.Monthly} {
		require.NotNil(t, window)
		require.Equal(t, 100.0, window.Percentage)
		require.Zero(t, window.RemainingUSD)
	}
}
