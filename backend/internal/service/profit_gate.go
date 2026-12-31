package service

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
)

// profitGateDownstream returns D for the request: the user's effective group
// multiplier (override first, else group default) times the peak multiplier at
// pricingAt. It is evaluated once per call site from the request context.
func profitGateDownstream(ctx context.Context, group *Group, resolve func(userID int64, groupDefault float64) float64, pricingAt time.Time) float64 {
	rate := group.RateMultiplier
	if userID, _ := ctx.Value(ctxkey.UserID).(int64); userID > 0 && resolve != nil {
		rate = resolve(userID, group.RateMultiplier)
	}
	return profitDownstreamMultiplier(rate, group, pricingAt)
}

// profitControlAdmitsAccount is the single per-account admission check used by
// the gateway candidate filter and the OpenAI request-compat filter. It returns
// true when no profit gate is installed for the request, or when the request is
// suppressed (media, count_tokens, Live). A vetoed account is recorded in the
// request's veto budget, and an account already vetoed in this request is
// rejected again without being re-evaluated.
func profitControlAdmitsAccount(ctx context.Context, account *Account, gate *profitGate) bool {
	if gate == nil || account == nil || profitControlSuppressed(ctx) {
		return true
	}
	budget := profitVetoBudgetFromContext(ctx)
	if budget != nil && budget.isVetoed(account.ID) {
		return false
	}
	admitted, reason := ProfitAdmits(account.UpstreamCostMultiplier, gate.downstreamD, gate.margin, gate.buffer)
	if !admitted {
		budget.recordVeto(account.ID)
		slog.Debug("profit_control_reject", "account_id", account.ID, "group_id", gate.groupID, "reason", reason)
	}
	return admitted
}

// profitControlSuppressKey marks a request whose route must not run profit
// control: media generation, count_tokens and Live. The marker is set before the
// first account selection and is inherited by every later selection in the same
// request (sticky recheck, failover reselection, billing).
type profitControlSuppressKey struct{}

// WithProfitControlSuppressed returns ctx marked so no profit gate is created or
// applied and no veto budget is consumed for the request.
func WithProfitControlSuppressed(ctx context.Context) context.Context {
	return context.WithValue(ctx, profitControlSuppressKey{}, true)
}

func profitControlSuppressed(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	suppressed, _ := ctx.Value(profitControlSuppressKey{}).(bool)
	return suppressed
}

// ProfitVetoCount reports how many distinct accounts profit control has vetoed
// for the request in ctx. It is 0 when no budget is attached.
func ProfitVetoCount(ctx context.Context) int {
	return profitVetoBudgetFromContext(ctx).VetoCount()
}

// RecordProfitVetoForRequest marks accountID as vetoed in the request budget of ctx.
// It exists so handler tests can seed a veto without running a full selection.
func RecordProfitVetoForRequest(ctx context.Context, accountID int64) {
	profitVetoBudgetFromContext(ctx).recordVeto(accountID)
}

// profitVetoBudgetLimit caps how many distinct accounts one request may veto.
// Vetoes beyond the cap are still rejected for that selection, but they are not
// tracked, so the tracking state never grows past this bound.
const profitVetoBudgetLimit = 10

// ProfitVetoBudget tracks profit-vetoed accounts for one client request across
// every failover iteration. It is created once per request by
// WithProfitVetoBudget.
type ProfitVetoBudget struct {
	mu     sync.Mutex
	vetoed map[int64]struct{}
}

type profitVetoBudgetKey struct{}

// WithProfitVetoBudget attaches a veto budget to ctx. An existing budget is kept,
// so calling it again inside the same request does not reset the count.
func WithProfitVetoBudget(ctx context.Context) context.Context {
	if profitVetoBudgetFromContext(ctx) != nil {
		return ctx
	}
	return context.WithValue(ctx, profitVetoBudgetKey{}, &ProfitVetoBudget{vetoed: make(map[int64]struct{})})
}

func profitVetoBudgetFromContext(ctx context.Context) *ProfitVetoBudget {
	if ctx == nil {
		return nil
	}
	budget, _ := ctx.Value(profitVetoBudgetKey{}).(*ProfitVetoBudget)
	return budget
}

// VetoCount returns how many distinct accounts this request has vetoed.
func (b *ProfitVetoBudget) VetoCount() int {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.vetoed)
}

func (b *ProfitVetoBudget) isVetoed(accountID int64) bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.vetoed[accountID]
	return ok
}

// recordVeto tracks accountID as vetoed. It is a no-op once the cap is reached.
func (b *ProfitVetoBudget) recordVeto(accountID int64) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.vetoed[accountID]; ok || len(b.vetoed) >= profitVetoBudgetLimit {
		return
	}
	b.vetoed[accountID] = struct{}{}
}

// profitGate is the request-scoped admission configuration for one group.
type profitGate struct {
	groupID     int64
	downstreamD float64
	margin      float64
	buffer      float64
}

type profitGateCtxKey struct{}

// withProfitGate installs a profit gate on ctx when the group has profit control
// enabled on a supported token platform. Groups without profit control leave ctx
// unchanged, so existing behaviour is untouched.
func withProfitGate(ctx context.Context, group *Group, resolve func(userID int64, groupDefault float64) float64, pricingAt time.Time) context.Context {
	if group == nil || !group.ProfitControlEnabled || !ProfitControlPlatformSupported(group.Platform) {
		return ctx
	}
	// Suppressed routes (media, count_tokens, Live) never create a gate.
	if profitControlSuppressed(ctx) {
		return ctx
	}
	gate := &profitGate{
		groupID:     group.ID,
		downstreamD: profitGateDownstream(ctx, group, resolve, pricingAt),
		margin:      group.ProfitMinMargin,
		buffer:      group.ProfitSafetyBuffer,
	}
	return context.WithValue(ctx, profitGateCtxKey{}, gate)
}

func profitGateFromContext(ctx context.Context) *profitGate {
	gate, _ := ctx.Value(profitGateCtxKey{}).(*profitGate)
	return gate
}

// profitGatePricingAt returns the instant used to price D. A WebSocket turn sets
// channelPricingStartKey to its own start time, so the peak multiplier follows the
// turn, not the connection. Other requests fall back to the selection-time clock.
func profitGatePricingAt(ctx context.Context) time.Time {
	if turnAt, ok := ctx.Value(channelPricingStartKey{}).(time.Time); ok && !turnAt.IsZero() {
		return turnAt
	}
	return time.Now()
}

// profitControlRejectThreshold is the reason returned by the OpenAI request-compat
// filter when the profit gate vetoes an account.
const profitControlRejectThreshold = "profit_threshold"

// withOpenAIProfitGate installs the R08 gate for the OpenAI text scheduler. It
// reads the group from the scheduler snapshot and reuses the request-level user
// rate resolver. Missing group config fails open with a warning.
func (s *OpenAIGatewayService) withOpenAIProfitGate(ctx context.Context, groupID *int64) context.Context {
	if s == nil || groupID == nil || *groupID <= 0 {
		return ctx
	}
	if existing := profitGateFromContext(ctx); existing != nil && existing.groupID == *groupID {
		return ctx
	}
	var group *Group
	if ctxGroup, ok := ctx.Value(ctxkey.Group).(*Group); ok && IsGroupContextValid(ctxGroup) && ctxGroup.ID == *groupID {
		group = ctxGroup
	} else if s.schedulerSnapshot != nil && s.schedulerSnapshot.groupRepo != nil {
		g, err := s.schedulerSnapshot.groupRepo.GetByIDLite(ctx, *groupID)
		if err != nil {
			slog.Warn("profit_control_group_load_failed", "group_id", *groupID, "error", err)
			return ctx
		}
		group = g
	}
	if group == nil || !group.ProfitControlEnabled {
		return ctx
	}
	return withProfitGate(ctx, group, func(userID int64, groupDefault float64) float64 {
		if s.userGroupRateResolver == nil {
			return groupDefault
		}
		return s.userGroupRateResolver.Resolve(ctx, userID, group.ID, groupDefault)
	}, profitGatePricingAt(ctx))
}

// WithOpenAITurnPricingContext freezes the current turn timestamp and installs
// a fresh profit gate for that turn so long-lived WebSocket connections re-check
// profitability across peak/off-peak transitions.
func (s *OpenAIGatewayService) WithOpenAITurnPricingContext(ctx context.Context, groupID *int64) (context.Context, time.Time) {
	if ctx == nil {
		ctx = context.Background()
	}
	turnAt := time.Now()
	turnCtx := context.WithValue(ctx, channelPricingStartKey{}, turnAt)
	if s == nil || groupID == nil || *groupID <= 0 {
		return turnCtx, turnAt
	}
	var group *Group
	if ctxGroup, ok := ctx.Value(ctxkey.Group).(*Group); ok && IsGroupContextValid(ctxGroup) && ctxGroup.ID == *groupID {
		group = ctxGroup
	} else if s.schedulerSnapshot != nil && s.schedulerSnapshot.groupRepo != nil {
		g, err := s.schedulerSnapshot.groupRepo.GetByIDLite(ctx, *groupID)
		if err != nil {
			slog.Warn("profit_control_group_load_failed", "group_id", *groupID, "error", err)
			return turnCtx, turnAt
		}
		group = g
	}
	if group == nil || !group.ProfitControlEnabled {
		return turnCtx, turnAt
	}
	return withProfitGate(turnCtx, group, func(userID int64, groupDefault float64) float64 {
		if s.userGroupRateResolver == nil {
			return groupDefault
		}
		return s.userGroupRateResolver.Resolve(turnCtx, userID, group.ID, groupDefault)
	}, turnAt), turnAt
}

// ProfitControlVetoLatest evaluates the active profit gate against the latest
// cached account snapshot (falling back to selected when fresher or unavailable).
func (s *OpenAIGatewayService) ProfitControlVetoLatest(ctx context.Context, selected *Account) (*Account, bool, string) {
	gate := profitGateFromContext(ctx)
	if gate == nil || selected == nil || profitControlSuppressed(ctx) {
		return selected, false, ""
	}
	latest := selected
	if s != nil && s.schedulerSnapshot != nil {
		refreshed, err := s.schedulerSnapshot.GetAccount(ctx, selected.ID)
		if err != nil || refreshed == nil {
			slog.Warn("profit_control_account_refresh_failed", "group_id", gate.groupID, "account_id", selected.ID, "error", err)
		} else if !refreshed.UpdatedAt.Before(selected.UpdatedAt) {
			latest = refreshed
		}
	}
	admitted, reason := ProfitAdmits(latest.UpstreamCostMultiplier, gate.downstreamD, gate.margin, gate.buffer)
	if !admitted {
		return latest, true, reason
	}
	return latest, false, ""
}
