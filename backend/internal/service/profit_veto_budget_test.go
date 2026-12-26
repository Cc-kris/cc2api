//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// vetoTestGate is D=1, margin=0.3, buffer=0, so the admission threshold is 0.7.
func vetoTestGate() *profitGate {
	return &profitGate{groupID: 1, downstreamD: 1, margin: 0.3, buffer: 0}
}

// TestProfitVetoBudgetCapsDistinctVetoes covers V09-AC24: one request may veto at
// most profitVetoBudgetLimit distinct accounts. Every rejected account is still
// rejected, but accounts past the cap are not tracked, so tracking stays bounded.
func TestProfitVetoBudgetCapsDistinctVetoes(t *testing.T) {
	ctx := WithProfitVetoBudget(context.Background())
	gate := vetoTestGate()

	for id := int64(1); id <= 12; id++ {
		account := &Account{ID: id, UpstreamCostMultiplier: u("0.8")}
		require.False(t, profitControlAdmitsAccount(ctx, account, gate), "account %d must be vetoed", id)
	}

	require.Equal(t, profitVetoBudgetLimit, ProfitVetoCount(ctx))
	require.Equal(t, 10, ProfitVetoCount(ctx))
}

// TestProfitVetoedAccountIsNotRetried covers V09-AC24: once an account is vetoed
// in a request, a later evaluation in that request rejects it without re-reading
// its cost. Here the account's U is lowered to an admissible value after the veto;
// it must still be rejected.
func TestProfitVetoedAccountIsNotRetried(t *testing.T) {
	ctx := WithProfitVetoBudget(context.Background())
	gate := vetoTestGate()
	account := &Account{ID: 42, UpstreamCostMultiplier: u("0.8")}

	require.False(t, profitControlAdmitsAccount(ctx, account, gate))
	require.Equal(t, 1, ProfitVetoCount(ctx))

	account.UpstreamCostMultiplier = u("0.5")
	require.False(t, profitControlAdmitsAccount(ctx, account, gate), "vetoed account must stay vetoed for the request")
	require.Equal(t, 1, ProfitVetoCount(ctx), "re-evaluating a vetoed account must not count a second veto")
}

// TestProfitVetoBudgetIsPerRequest checks that budgets do not leak between requests.
func TestProfitVetoBudgetIsPerRequest(t *testing.T) {
	gate := vetoTestGate()
	first := WithProfitVetoBudget(context.Background())
	second := WithProfitVetoBudget(context.Background())

	require.False(t, profitControlAdmitsAccount(first, &Account{ID: 7, UpstreamCostMultiplier: u("0.9")}, gate))
	require.Equal(t, 1, ProfitVetoCount(first))
	require.Equal(t, 0, ProfitVetoCount(second))
}

// TestWithProfitVetoBudgetKeepsExistingBudget checks that a second attach inside the
// same request does not reset the veto count.
func TestWithProfitVetoBudgetKeepsExistingBudget(t *testing.T) {
	ctx := WithProfitVetoBudget(context.Background())
	require.False(t, profitControlAdmitsAccount(ctx, &Account{ID: 3, UpstreamCostMultiplier: u("0.9")}, vetoTestGate()))

	again := WithProfitVetoBudget(ctx)
	require.Equal(t, 1, ProfitVetoCount(again))
}

// TestProfitControlSuppressedSkipsGateAndBudget covers V09-AC233: a suppressed
// request (media, count_tokens, Live) admits a vetoed account and consumes no veto
// budget, even when a gate is present in the context.
func TestProfitControlSuppressedSkipsGateAndBudget(t *testing.T) {
	ctx := WithProfitVetoBudget(context.Background())
	ctx = WithProfitControlSuppressed(ctx)
	gate := vetoTestGate()

	require.True(t, profitControlAdmitsAccount(ctx, &Account{ID: 5, UpstreamCostMultiplier: u("0.95")}, gate))
	require.Equal(t, 0, ProfitVetoCount(ctx))
}

// TestSuppressedContextCreatesNoGate covers V09-AC233: withProfitGate must not
// install a gate on a suppressed request, so later helpers cannot re-create one.
func TestSuppressedContextCreatesNoGate(t *testing.T) {
	group := &Group{
		ID:                   9,
		Platform:             PlatformAnthropic,
		RateMultiplier:       1,
		ProfitControlEnabled: true,
		ProfitMinMargin:      0.3,
	}
	ctx := WithProfitControlSuppressed(context.Background())

	gated := withProfitGate(ctx, group, nil, time.Now())
	require.Nil(t, profitGateFromContext(gated))

	plain := withProfitGate(context.Background(), group, nil, time.Now())
	require.NotNil(t, profitGateFromContext(plain), "text requests must still install the gate")
}

// TestProfitVetoBudgetNilSafeWithoutBudget checks that a request without an attached
// budget still rejects vetoed accounts; it just tracks nothing.
func TestProfitVetoBudgetNilSafeWithoutBudget(t *testing.T) {
	ctx := context.Background()
	require.False(t, profitControlAdmitsAccount(ctx, &Account{ID: 1, UpstreamCostMultiplier: u("0.8")}, vetoTestGate()))
	require.Equal(t, 0, ProfitVetoCount(ctx))
}
