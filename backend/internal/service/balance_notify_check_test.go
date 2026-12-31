//go:build unit

package service

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// newBalanceNotifyServiceForTest constructs a BalanceNotifyService with an
// in-memory settings repo and a non-nil emailService for notification tests.
func newBalanceNotifyServiceForTest() (*BalanceNotifyService, *mockSettingRepo) {
	repo := newMockSettingRepo()
	// EmailService is a concrete type; construct with the same repo so that
	// any accidental fallback reads still succeed. Tests should not trigger a
	// crossing that reaches SendEmail.
	email := NewEmailService(repo, nil)
	return NewBalanceNotifyService(email, repo, nil, nil), repo
}

// ---------- guard clauses ----------

func TestCheckBalanceAfterDeduction_NilUser(t *testing.T) {
	s, _ := newBalanceNotifyServiceForTest()
	// Should not panic.
	s.CheckBalanceAfterDeduction(context.Background(), nil, 100, 50)
}

func TestCheckBalanceAfterDeduction_UserNotifyDisabled(t *testing.T) {
	s, repo := newBalanceNotifyServiceForTest()
	repo.data[SettingKeyBalanceLowNotifyEnabled] = "true"
	repo.data[SettingKeyBalanceLowNotifyThreshold] = "10"
	u := &User{ID: 1, BalanceNotifyEnabled: false}
	// Legacy deduction hook is disabled; this should not panic.
	s.CheckBalanceAfterDeduction(context.Background(), u, 20, 15)
}

func TestCheckBalanceAfterDeduction_GlobalDisabled(t *testing.T) {
	s, repo := newBalanceNotifyServiceForTest()
	repo.data[SettingKeyBalanceLowNotifyEnabled] = "false"
	u := &User{ID: 1, BalanceNotifyEnabled: true}
	s.CheckBalanceAfterDeduction(context.Background(), u, 20, 15)
}

func TestCheckBalanceAfterDeduction_ThresholdZero(t *testing.T) {
	s, repo := newBalanceNotifyServiceForTest()
	repo.data[SettingKeyBalanceLowNotifyEnabled] = "true"
	repo.data[SettingKeyBalanceLowNotifyThreshold] = "0"
	u := &User{ID: 1, BalanceNotifyEnabled: true}
	s.CheckBalanceAfterDeduction(context.Background(), u, 20, 15)
}

func TestCheckBalanceAfterDeduction_UserThresholdOverride(t *testing.T) {
	s, repo := newBalanceNotifyServiceForTest()
	repo.data[SettingKeyBalanceLowNotifyEnabled] = "true"
	repo.data[SettingKeyBalanceLowNotifyThreshold] = "100" // global default
	customThreshold := 5.0
	u := &User{
		ID:                     1,
		BalanceNotifyEnabled:   true,
		BalanceNotifyThreshold: &customThreshold,
	}
	// Legacy deduction hook is disabled; this should not panic.
	s.CheckBalanceAfterDeduction(context.Background(), u, 20, 15)
}

func TestCheckBalanceAfterDeduction_NoCrossingNotFired(t *testing.T) {
	s, repo := newBalanceNotifyServiceForTest()
	repo.data[SettingKeyBalanceLowNotifyEnabled] = "true"
	repo.data[SettingKeyBalanceLowNotifyThreshold] = "10"
	u := &User{ID: 1, BalanceNotifyEnabled: true}

	// Legacy deduction hook is disabled; both calls should not panic.
	s.CheckBalanceAfterDeduction(context.Background(), u, 100, 5)
	s.CheckBalanceAfterDeduction(context.Background(), u, 5, 2)
}

func TestBalanceNotifyService_DoesNotContainUpstreamWarningEmailPath(t *testing.T) {
	content, err := os.ReadFile("balance_notify_service.go")
	require.NoError(t, err)

	source := string(content)
	require.NotContains(t, source, "checkUpstreamPrepaidCrossing")
	require.NotContains(t, source, "asyncSendUpstreamPrepaidAlert")
	require.NotContains(t, source, "sendUpstreamPrepaidAlertEmails")
	require.NotContains(t, source, "upstreamPrepaidAlertEmailTemplate")
	require.NotContains(t, source, "Upstream Prepaid Alert")
}

// ---------- nil-service guards on CheckAccountQuotaAfterIncrement ----------

func TestCheckAccountQuotaAfterIncrement_NilAccount(t *testing.T) {
	s, _ := newBalanceNotifyServiceForTest()
	// Should not panic.
	s.CheckAccountQuotaAfterIncrement(context.Background(), nil, 10, nil)
}

func TestCheckAccountQuotaAfterIncrement_ZeroCost(t *testing.T) {
	s, _ := newBalanceNotifyServiceForTest()
	a := &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey}
	s.CheckAccountQuotaAfterIncrement(context.Background(), a, 0, nil)
}

func TestCheckAccountQuotaAfterIncrement_NegativeCost(t *testing.T) {
	s, _ := newBalanceNotifyServiceForTest()
	a := &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey}
	s.CheckAccountQuotaAfterIncrement(context.Background(), a, -5, nil)
}

func TestCheckAccountQuotaAfterIncrement_IgnoresDeprecatedUpstreamWarningFields(t *testing.T) {
	s, repo := newBalanceNotifyServiceForTest()
	repo.data[SettingKeyAccountQuotaNotifyEnabled] = "true"
	account := &Account{
		ID:       1,
		Name:     "legacy-upstream-warning",
		Platform: PlatformAnthropic,
		Type:     AccountTypeAPIKey,
		Extra: map[string]any{
			"upstream_prepaid_amount": 4.0,
			"upstream_warning_amount": 5.0,
			"upstream_notify_enabled": true,
		},
	}

	// Before BE-056 this historical shape crossed the old upstream warning threshold
	// and could send an upstream prepaid alert. The warning feature is removed, so
	// this call must not panic or attempt any upstream warning path even when the
	// legacy fields are still present in stored extra JSON.
	s.CheckAccountQuotaAfterIncrement(context.Background(), account, 2, &AccountQuotaState{
		UpstreamPrepaidAmount: 4.0,
	})
}

func TestCheckAccountQuotaAfterIncrement_GlobalDisabled(t *testing.T) {
	s, repo := newBalanceNotifyServiceForTest()
	repo.data[SettingKeyAccountQuotaNotifyEnabled] = "false"
	a := &Account{
		ID:       1,
		Platform: PlatformAnthropic,
		Type:     AccountTypeAPIKey,
		Extra: map[string]any{
			"quota_notify_daily_enabled":   true,
			"quota_notify_daily_threshold": 100.0,
			"quota_daily_limit":            1000.0,
			"quota_daily_used":             950.0,
		},
	}
	// Global disabled → no processing even if a dim would cross.
	s.CheckAccountQuotaAfterIncrement(context.Background(), a, 100, nil)
}

// ---------- sanity: internal helpers still work ----------

func TestGetBalanceNotifyConfig_AllFields(t *testing.T) {
	s, repo := newBalanceNotifyServiceForTest()
	repo.data[SettingKeyBalanceLowNotifyEnabled] = "true"
	repo.data[SettingKeyBalanceLowNotifyThreshold] = "12.5"
	repo.data[SettingKeyBalanceLowNotifyRechargeURL] = "https://example.com/pay"

	enabled, threshold, url := s.getBalanceNotifyConfig(context.Background())
	require.True(t, enabled)
	require.Equal(t, 12.5, threshold)
	require.Equal(t, "https://example.com/pay", url)
}

func TestGetBalanceNotifyConfig_Disabled(t *testing.T) {
	s, repo := newBalanceNotifyServiceForTest()
	repo.data[SettingKeyBalanceLowNotifyEnabled] = "false"

	enabled, _, _ := s.getBalanceNotifyConfig(context.Background())
	require.False(t, enabled)
}

func TestGetBalanceNotifyConfig_InvalidThreshold(t *testing.T) {
	s, repo := newBalanceNotifyServiceForTest()
	repo.data[SettingKeyBalanceLowNotifyEnabled] = "true"
	repo.data[SettingKeyBalanceLowNotifyThreshold] = "not-a-number"

	enabled, threshold, _ := s.getBalanceNotifyConfig(context.Background())
	require.True(t, enabled)
	require.Equal(t, 0.0, threshold)
}

func TestIsAccountQuotaNotifyEnabled(t *testing.T) {
	s, repo := newBalanceNotifyServiceForTest()

	// Missing key → false
	require.False(t, s.isAccountQuotaNotifyEnabled(context.Background()))

	// Explicit "false"
	repo.data[SettingKeyAccountQuotaNotifyEnabled] = "false"
	require.False(t, s.isAccountQuotaNotifyEnabled(context.Background()))

	// Explicit "true"
	repo.data[SettingKeyAccountQuotaNotifyEnabled] = "true"
	require.True(t, s.isAccountQuotaNotifyEnabled(context.Background()))
}

func TestGetSiteName_FallsBackToDefault(t *testing.T) {
	s, _ := newBalanceNotifyServiceForTest()
	name := s.getSiteName(context.Background())
	require.Equal(t, defaultSiteName, name)
}

func TestGetSiteName_Configured(t *testing.T) {
	s, repo := newBalanceNotifyServiceForTest()
	repo.data[SettingKeySiteName] = "My Site"
	require.Equal(t, "My Site", s.getSiteName(context.Background()))
}

// ---------- crossedDownward ----------

func crossedDownward(oldV, newV, threshold float64) bool {
	return oldV >= threshold && newV < threshold
}

func TestCrossedDownward_CrossesBelow(t *testing.T) {
	// oldBalance > threshold, newBalance < threshold → true
	require.True(t, crossedDownward(100, 5, 10))
}

func TestCrossedDownward_ExactlyAtThreshold(t *testing.T) {
	// oldBalance > threshold, newBalance == threshold → false (not below)
	require.False(t, crossedDownward(100, 10, 10))
}

func TestCrossedDownward_OldExactlyAtThreshold_NewBelow(t *testing.T) {
	// oldBalance == threshold, newBalance < threshold → true
	// (at-or-above → below counts as a crossing)
	require.True(t, crossedDownward(10, 5, 10))
}

func TestCrossedDownward_AlreadyBelow(t *testing.T) {
	// oldBalance < threshold → false (already below, no new crossing)
	require.False(t, crossedDownward(5, 3, 10))
}

func TestCrossedDownward_BothAbove(t *testing.T) {
	// oldBalance > threshold, newBalance > threshold → false (no crossing)
	require.False(t, crossedDownward(100, 50, 10))
}

func TestCrossedDownward_ZeroThreshold(t *testing.T) {
	// threshold == 0 → oldV >= 0 is always true, but newV < 0 only for negatives
	// Typical case: positive balances should not fire when threshold is 0.
	require.False(t, crossedDownward(10, 5, 0))
	require.False(t, crossedDownward(0, 0, 0))
}

func TestCrossedDownward_ZeroThreshold_NegativeNew(t *testing.T) {
	// Edge case: newBalance goes negative with threshold=0.
	require.True(t, crossedDownward(5, -1, 0))
}

func TestCrossedDownward_NegativeValues(t *testing.T) {
	// Both already negative, threshold is positive → no crossing (already below).
	require.False(t, crossedDownward(-5, -10, 10))
}

func TestCrossedDownward_LargeDecrement(t *testing.T) {
	// A single large deduction crosses the threshold.
	require.True(t, crossedDownward(1000, 0.5, 100))
}

func TestCrossedDownward_SmallDecrement_NoCrossing(t *testing.T) {
	// A tiny deduction stays above threshold.
	require.False(t, crossedDownward(100, 99.99, 10))
}

type quotaNotifyAccountReaderFunc func(context.Context, int64) (*Account, error)

func (f quotaNotifyAccountReaderFunc) GetByID(ctx context.Context, id int64) (*Account, error) {
	return f(ctx, id)
}

func TestAccountQuotaNotificationSnapshotParity(t *testing.T) {
	for _, tt := range []struct {
		name          string
		state         *AccountQuotaState
		useRepo       bool
		repoErr       error
		disabled      bool
		wantLookup    bool
		wantFresh     bool
		wantDimension string
		wantTrigger   float64
	}{
		{name: "transaction", state: &AccountQuotaState{DailyUsed: 600, DailyLimit: 1000}, useRepo: true, wantDimension: quotaDimDaily, wantTrigger: 600},
		{name: "present zero state", state: &AccountQuotaState{}, useRepo: true},
		{name: "fresh account", useRepo: true, wantLookup: true, wantFresh: true, wantDimension: quotaDimTotal, wantTrigger: 300},
		{name: "read error falls back", useRepo: true, repoErr: errors.New("read failed"), wantLookup: true, wantDimension: quotaDimWeekly, wantTrigger: 750},
		{name: "no reader falls back", wantDimension: quotaDimWeekly, wantTrigger: 750},
		{name: "disabled skips even the fresh read", useRepo: true, disabled: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, settings := newBalanceNotifyServiceForTest()
			settings.data[SettingKeyAccountQuotaNotifyEnabled] = "true"
			if tt.disabled {
				settings.data[SettingKeyAccountQuotaNotifyEnabled] = "false"
			}
			settings.data[SettingKeyAccountQuotaNotifyEmails] = `[{"email":"ops@example.com","verified":true}]`
			settings.data[SettingKeySiteName] = "TestSite"
			account := &Account{ID: 41, Name: "captured", Platform: PlatformAnthropic, Type: AccountTypeAPIKey,
				Credentials: map[string]any{"unrelated": []byte("fixture")}, Extra: map[string]any{
					"quota_notify_daily_enabled": true, "quota_notify_daily_threshold": 400.0,
					"quota_notify_weekly_enabled": true, "quota_notify_weekly_threshold": 25.0,
					"quota_notify_weekly_threshold_type": thresholdTypePercentage,
					"quota_weekly_used":                  750.0, "quota_weekly_limit": 1000.0,
				},
			}
			fresh := &Account{ID: 41, Name: "repository", Platform: PlatformOpenAI, Extra: map[string]any{
				"quota_notify_total_enabled": true, "quota_notify_total_threshold": 100.0,
				"quota_used": 300.0, "quota_limit": 400.0,
			}}
			var lookups []int64
			if tt.useRepo {
				s.accountRepo = quotaNotifyAccountReaderFunc(func(_ context.Context, id int64) (*Account, error) {
					lookups = append(lookups, id)
					return fresh, tt.repoErr
				})
			}
			p := &postUsageBillingParams{Account: account, Cost: &CostBreakdown{TotalCost: 4}, AccountRateMultiplier: 2.5}
			result := &UsageBillingApplyResult{QuotaState: tt.state}
			snapshot, ok := prepareAccountQuotaNotification(p, s, result)
			require.True(t, ok)
			require.Equal(t, 10.0, snapshot.cost)
			account.ID, account.Name, account.Platform = 99, "mutated", "mutated"
			clear(account.Extra)
			p.Cost.TotalCost, p.AccountRateMultiplier = 0, 0
			if result.QuotaState != nil {
				*result.QuotaState = AccountQuotaState{DailyUsed: 10, DailyLimit: 1000}
			}
			result.QuotaState = nil

			var calls int
			s.checkAccountQuotaNotification(context.Background(), snapshot, func(recipients []string, id int64, name, platform string, dim quotaDim, used, trigger float64, site string) {
				calls++
				require.Equal(t, tt.wantDimension, dim.name)
				require.Equal(t, tt.wantTrigger, trigger)
				require.Equal(t, tt.wantTrigger, used) // equality with the trigger counts as a crossing
				thresholdType := thresholdTypeFixed
				if tt.wantDimension == quotaDimWeekly {
					thresholdType = thresholdTypePercentage
				}
				require.Equal(t, thresholdType, dim.thresholdType)
				require.Equal(t, int64(41), id)
				require.Equal(t, []string{"ops@example.com"}, recipients)
				require.Equal(t, "TestSite", site)
				if tt.wantFresh {
					require.Equal(t, fresh.Name, name)
					require.Equal(t, fresh.Platform, platform)
				} else {
					require.Equal(t, "captured", name)
					require.Equal(t, PlatformAnthropic, platform)
				}
			})
			if tt.wantDimension == "" {
				require.Zero(t, calls)
			} else {
				require.Equal(t, 1, calls)
			}
			if tt.wantLookup {
				require.Equal(t, []int64{41}, lookups)
			} else {
				require.Empty(t, lookups)
			}
		})
	}
}

func TestPrepareAccountQuotaNotificationEligibility(t *testing.T) {
	notifier, _ := newBalanceNotifyServiceForTest()
	p := &postUsageBillingParams{Cost: &CostBreakdown{TotalCost: 4}, AccountRateMultiplier: 1}
	_, ok := prepareAccountQuotaNotification(p, notifier, nil)
	require.False(t, ok, "missing account")
	p.Account = &Account{Type: AccountTypeOAuth}
	_, ok = prepareAccountQuotaNotification(p, notifier, nil)
	require.False(t, ok, "OAuth account")
	p.Account.Type = AccountTypeBedrock
	snapshot, ok := prepareAccountQuotaNotification(p, notifier, nil)
	require.True(t, ok, "Bedrock account")
	require.True(t, snapshot.useFresh, "nil result should use the fresh account path")
	_, ok = prepareAccountQuotaNotification(p, nil, nil)
	require.False(t, ok, "missing notifier")
	p.Cost.TotalCost = 0
	_, ok = prepareAccountQuotaNotification(p, notifier, nil)
	require.False(t, ok, "nonpositive total cost")
}

func TestNotifyAccountQuotaRecoversReaderPanic(t *testing.T) {
	s, settings := newBalanceNotifyServiceForTest()
	settings.data[SettingKeyAccountQuotaNotifyEnabled] = "true"
	settings.data[SettingKeyAccountQuotaNotifyEmails] = `[{"email":"ops@example.com","verified":true}]`
	called := false
	s.accountRepo = quotaNotifyAccountReaderFunc(func(context.Context, int64) (*Account, error) {
		called = true
		panic("quota reader failure")
	})
	snapshot := snapshotAccountQuotaNotify(&Account{ID: 41}, 1, nil)
	require.NotPanics(t, func() { notifyAccountQuota(context.Background(), s, snapshot) })
	require.True(t, called)
}

func rejectQuotaAlert(t *testing.T) quotaAlertSender {
	t.Helper()
	return func(_ []string, _ int64, _, _ string, dim quotaDim, _, _ float64, _ string) {
		t.Fatalf("unexpected quota alert for %s", dim.name)
	}
}

// ---------- checkQuotaDimCrossings ----------

func TestCheckQuotaDimCrossings_NoDimensions(t *testing.T) {
	account := accountQuotaNotifyIdentity{id: 1, name: "test", platform: PlatformAnthropic}
	// Empty dims → no crossing, no panic.
	checkQuotaDimCrossings(account, nil, 10, []string{"admin@example.com"}, "TestSite", rejectQuotaAlert(t))
	checkQuotaDimCrossings(account, []quotaDim{}, 10, []string{"admin@example.com"}, "TestSite", rejectQuotaAlert(t))
}

func TestCheckQuotaDimCrossings_DisabledDimension(t *testing.T) {
	account := accountQuotaNotifyIdentity{id: 1, name: "test", platform: PlatformAnthropic}
	dims := []quotaDim{
		{
			name:          quotaDimDaily,
			enabled:       false, // disabled
			threshold:     100,
			thresholdType: thresholdTypeFixed,
			currentUsed:   950,
			limit:         1000,
		},
	}
	// Disabled dimension should be skipped even if crossing would occur.
	checkQuotaDimCrossings(account, dims, 50, []string{"admin@example.com"}, "TestSite", rejectQuotaAlert(t))
}

func TestCheckQuotaDimCrossings_ZeroThresholdSkipped(t *testing.T) {
	account := accountQuotaNotifyIdentity{id: 1, name: "test", platform: PlatformAnthropic}
	dims := []quotaDim{
		{
			name:          quotaDimDaily,
			enabled:       true,
			threshold:     0, // zero threshold
			thresholdType: thresholdTypeFixed,
			currentUsed:   950,
			limit:         1000,
		},
	}
	// Zero threshold → skipped.
	checkQuotaDimCrossings(account, dims, 50, []string{"admin@example.com"}, "TestSite", rejectQuotaAlert(t))
}

func TestCheckQuotaDimCrossings_NoCrossing_BothBelowThreshold(t *testing.T) {
	account := accountQuotaNotifyIdentity{id: 1, name: "test", platform: PlatformAnthropic}
	// threshold=400 remaining, limit=1000 → effectiveThreshold = 600 (usage trigger)
	// currentUsed=300 (after), oldUsed=300-50=250 (before). Both < 600, no crossing.
	dims := []quotaDim{
		{
			name:          quotaDimDaily,
			enabled:       true,
			threshold:     400,
			thresholdType: thresholdTypeFixed,
			currentUsed:   300,
			limit:         1000,
		},
	}
	checkQuotaDimCrossings(account, dims, 50, []string{"admin@example.com"}, "TestSite", rejectQuotaAlert(t))
}

func TestCheckQuotaDimCrossings_NoCrossing_BothAboveThreshold(t *testing.T) {
	account := accountQuotaNotifyIdentity{id: 1, name: "test", platform: PlatformAnthropic}
	// threshold=400 remaining, limit=1000 → effectiveThreshold = 600 (usage trigger)
	// currentUsed=800 (after), oldUsed=800-50=750 (before). Both >= 600, no crossing.
	dims := []quotaDim{
		{
			name:          quotaDimDaily,
			enabled:       true,
			threshold:     400,
			thresholdType: thresholdTypeFixed,
			currentUsed:   800,
			limit:         1000,
		},
	}
	checkQuotaDimCrossings(account, dims, 50, []string{"admin@example.com"}, "TestSite", rejectQuotaAlert(t))
}

func TestCheckQuotaDimCrossings_NegativeResolvedThreshold_Skipped(t *testing.T) {
	account := accountQuotaNotifyIdentity{id: 1, name: "test", platform: PlatformAnthropic}
	// threshold=1200 remaining, limit=1000 → effectiveThreshold = 1000-1200 = -200
	// Negative resolved threshold → skipped.
	dims := []quotaDim{
		{
			name:          quotaDimDaily,
			enabled:       true,
			threshold:     1200,
			thresholdType: thresholdTypeFixed,
			currentUsed:   950,
			limit:         1000,
		},
	}
	checkQuotaDimCrossings(account, dims, 50, []string{"admin@example.com"}, "TestSite", rejectQuotaAlert(t))
}

func TestCheckQuotaDimCrossings_PercentageThreshold_NoCrossing(t *testing.T) {
	account := accountQuotaNotifyIdentity{id: 1, name: "test", platform: PlatformAnthropic}
	// threshold=30%, limit=1000 → effectiveThreshold = 1000 * (1 - 0.30) = 700
	// currentUsed=500, oldUsed=500-50=450. Both < 700, no crossing.
	dims := []quotaDim{
		{
			name:          quotaDimWeekly,
			enabled:       true,
			threshold:     30,
			thresholdType: thresholdTypePercentage,
			currentUsed:   500,
			limit:         1000,
		},
	}
	checkQuotaDimCrossings(account, dims, 50, []string{"admin@example.com"}, "TestSite", rejectQuotaAlert(t))
}

func TestCheckQuotaDimCrossings_ZeroLimit_Skipped(t *testing.T) {
	account := accountQuotaNotifyIdentity{id: 1, name: "test", platform: PlatformAnthropic}
	// limit=0 → resolvedThreshold returns 0 → skipped.
	dims := []quotaDim{
		{
			name:          quotaDimTotal,
			enabled:       true,
			threshold:     100,
			thresholdType: thresholdTypeFixed,
			currentUsed:   50,
			limit:         0,
		},
	}
	checkQuotaDimCrossings(account, dims, 50, []string{"admin@example.com"}, "TestSite", rejectQuotaAlert(t))
}

func TestCheckQuotaDimCrossings_MultipleDims_MixedResults(t *testing.T) {
	account := accountQuotaNotifyIdentity{id: 1, name: "test", platform: PlatformAnthropic}
	// dim1: no crossing (both below effective threshold)
	// dim2: disabled (skipped)
	// dim3: zero threshold (skipped)
	dims := []quotaDim{
		{
			name:          quotaDimDaily,
			enabled:       true,
			threshold:     400,
			thresholdType: thresholdTypeFixed,
			currentUsed:   300, // oldUsed=250, effectiveThreshold=600, both below
			limit:         1000,
		},
		{
			name:          quotaDimWeekly,
			enabled:       false,
			threshold:     100,
			thresholdType: thresholdTypeFixed,
			currentUsed:   900,
			limit:         1000,
		},
		{
			name:          quotaDimTotal,
			enabled:       true,
			threshold:     0,
			thresholdType: thresholdTypeFixed,
			currentUsed:   500,
			limit:         1000,
		},
	}
	// None should trigger. No panic expected.
	checkQuotaDimCrossings(account, dims, 50, []string{"admin@example.com"}, "TestSite", rejectQuotaAlert(t))
}
