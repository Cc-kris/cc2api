package service

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
)

func (s *OpenAIGatewayService) newStickySelectionResult(ctx context.Context, account *Account, acquired bool, release func(), plan *AccountWaitPlan) (*AccountSelectionResult, error) {
	result, err := s.newSelectionResult(ctx, account, acquired, release, plan)
	if result != nil {
		result.stickySessionHit = true
	}
	return result, err
}
func applyLegacySelectionDecision(decision *OpenAIAccountScheduleDecision, selection *AccountSelectionResult) {
	if selection == nil || selection.Account == nil {
		return
	}
	decision.SelectedAccountID = selection.Account.ID
	decision.SelectedAccountType = selection.Account.Type
	if selection.stickySessionHit {
		decision.Layer = openAIAccountScheduleLayerSessionSticky
		decision.StickySessionHit = true
	}
}

// Membership must be rechecked after resolving a sticky ID: binding TTLs outlive group removals.
func openAIStickyAccountMatchesGroup(account *Account, groupID *int64) bool {
	if account == nil {
		return false
	}
	if groupID == nil {
		return len(account.AccountGroups) == 0 && len(account.GroupIDs) == 0 && len(account.Groups) == 0
	}
	for _, g := range account.AccountGroups {
		if g.GroupID == *groupID {
			return true
		}
	}
	for _, id := range account.GroupIDs {
		if id == *groupID {
			return true
		}
	}
	for _, g := range account.Groups {
		if g != nil && g.ID == *groupID {
			return true
		}
	}
	return false
}
func (s *OpenAIGatewayService) openAISimplePlatformPool(ctx context.Context, groupID *int64) bool {
	_, pinned := compositePlatformForGroup(ctx, groupID)
	return s != nil && s.cfg != nil && s.cfg.RunMode == config.RunModeSimple && !pinned
}

func (s *OpenAIGatewayService) openAIAccountMatchesCurrentGroup(ctx context.Context, account *Account, groupID *int64) bool {
	if account == nil {
		return false
	}
	if s.openAISimplePlatformPool(ctx, groupID) || openAIStickyAccountMatchesGroup(account, groupID) {
		return true
	}
	// Legacy snapshots may omit memberships. Verify through the scoped repository
	// query instead of treating missing metadata as authorization.
	if groupID == nil || len(account.AccountGroups)+len(account.GroupIDs)+len(account.Groups) > 0 || s.accountRepo == nil {
		return false
	}
	pool, err := s.accountRepo.ListSchedulableByGroupIDAndPlatform(ctx, *groupID, PlatformOpenAI)
	if err != nil {
		return false
	}
	for _, candidate := range pool {
		if candidate.ID == account.ID {
			return true
		}
	}
	return false
}

func (s *OpenAIGatewayService) selectLegacyAccountByPreviousResponse(ctx context.Context, request OpenAIAccountScheduleRequest) (*AccountSelectionResult, bool, error) {
	groupID, previousID, sessionHash, model := request.GroupID, request.PreviousResponseID, request.SessionHash, request.RequestedModel
	if previousID == "" {
		return nil, false, nil
	}
	if s.checkChannelPricingRestriction(ctx, groupID, model) {
		return nil, false, fmt.Errorf("%w supporting model: %s (channel pricing restriction)", ErrNoAvailableAccounts, model)
	}
	selected, err := s.SelectAccountByPreviousResponseID(ctx, groupID, previousID, model, request.ExcludedIDs, request.RequireCompact)
	if err != nil {
		return nil, false, err
	}
	if selected == nil || selected.Account == nil {
		return nil, false, nil
	}
	scheduler := &defaultOpenAIAccountScheduler{service: s}
	request.RequirePrivacySet = request.RequirePrivacySet || s.openAIGroupRequiresPrivacySet(ctx, groupID)
	selectedCtx := withOpenAIImageSizeStickyAccount(ctx, selected.Account.ID)
	if request.Controls.LowUpstreamRatePriorityEnabled {
		selected, err = s.confirmOpenAISelection(selectedCtx, request, selected)
		if selected == nil || err != nil {
			return nil, false, err
		}
	} else if !s.openAIAccountMatchesCurrentGroup(ctx, selected.Account, groupID) || !scheduler.isAccountRequestCompatible(selectedCtx, selected.Account, request) || !scheduler.isAccountTransportCompatible(selected.Account, request.RequiredTransport) {
		if selected.ReleaseFunc != nil {
			selected.ReleaseFunc()
		}
		return nil, false, nil
	}
	if sessionHash != "" {
		_ = s.BindStickySession(ctx, groupID, sessionHash, selected.Account.ID)
	}
	return selected, true, nil
}

const openAIQuotaHeadroomNeutralFactor = 0.5
const openAIQuotaHeadroomSecondaryLowRemain = 0.10
const openAIQuotaHeadroomSnapshotStaleAfter = 8 * time.Hour

func openAIQuotaHeadroomFactor(account *Account, now time.Time) float64 {
	if account == nil || len(account.Extra) == 0 || openAIQuotaHeadroomSnapshotStale(account.Extra, now) {
		return openAIQuotaHeadroomNeutralFactor
	}
	window5h, window7d := openAICanonicalQuotaWindows(account.Extra, now)
	if !window7d.hasUsed || window7d.reset {
		return openAIQuotaHeadroomNeutralFactor
	}
	factor := 1 - clamp01(window7d.usedPercent/100)
	if window5h.hasUsed && !window5h.reset {
		remaining := 1 - clamp01(window5h.usedPercent/100)
		if remaining < openAIQuotaHeadroomSecondaryLowRemain {
			factor *= openAIQuotaHeadroomNeutralFactor
		}
	}
	return factor
}

type openAICanonicalQuotaWindow struct {
	usedPercent float64
	hasUsed     bool
	reset       bool
}

// openAICanonicalQuotaWindows 优先读取 codex_5h/codex_7d 规范字段；
// 历史原始字段复用写入端 Normalize 的窗口分类，并将用量与同源窗口重置时间配对。
func openAICanonicalQuotaWindows(extra map[string]any, now time.Time) (window5h, window7d openAICanonicalQuotaWindow) {
	if len(extra) == 0 {
		return window5h, window7d
	}
	if used, ok := resolveAccountExtraNumber(extra, "codex_5h_used_percent"); ok {
		window5h = openAICanonicalQuotaWindow{usedPercent: used, hasUsed: true, reset: openAIQuotaWindowReset(extra, "5h", now)}
	}
	if used, ok := resolveAccountExtraNumber(extra, "codex_7d_used_percent"); ok {
		window7d = openAICanonicalQuotaWindow{usedPercent: used, hasUsed: true, reset: openAIQuotaWindowReset(extra, "7d", now)}
	}
	if window5h.hasUsed && window7d.hasUsed {
		return window5h, window7d
	}

	snapshot := &OpenAICodexUsageSnapshot{}
	if used, ok := resolveAccountExtraNumber(extra, "codex_primary_used_percent"); ok {
		snapshot.PrimaryUsedPercent = &used
	}
	if used, ok := resolveAccountExtraNumber(extra, "codex_secondary_used_percent"); ok {
		snapshot.SecondaryUsedPercent = &used
	}
	if minutes := parseExtraInt(extra["codex_primary_window_minutes"]); minutes > 0 {
		snapshot.PrimaryWindowMinutes = &minutes
	}
	if minutes := parseExtraInt(extra["codex_secondary_window_minutes"]); minutes > 0 {
		snapshot.SecondaryWindowMinutes = &minutes
	}
	normalized := snapshot.Normalize()
	if normalized == nil {
		return window5h, window7d
	}
	fromRaw := func(used *float64) openAICanonicalQuotaWindow {
		if used == nil {
			return openAICanonicalQuotaWindow{}
		}
		// Normalize 保留原始字段指针，据此配对同一窗口的用量和重置时间。
		window := "secondary"
		if used == snapshot.PrimaryUsedPercent {
			window = "primary"
		}
		return openAICanonicalQuotaWindow{usedPercent: *used, hasUsed: true, reset: openAIQuotaWindowReset(extra, window, now)}
	}
	if !window5h.hasUsed {
		window5h = fromRaw(normalized.Used5hPercent)
	}
	if !window7d.hasUsed {
		window7d = fromRaw(normalized.Used7dPercent)
	}
	return window5h, window7d
}

// openAISchedulingResetWindowEnd 优先返回未来的规范 Codex 5h 重置时间，回退到会话窗口结束时间。
func openAISchedulingResetWindowEnd(account *Account, now time.Time) (time.Time, bool) {
	if account == nil {
		return time.Time{}, false
	}
	if end, ok := openAICodexWindowResetAt(account.Extra, "5h"); ok && now.Before(end) {
		return end, true
	}
	if end := account.SessionWindowEnd; end != nil && now.Before(*end) {
		return *end, true
	}
	return time.Time{}, false
}

func resolveAccountExtraNumber(extra map[string]any, keys ...string) (float64, bool) {
	for _, key := range keys {
		if value, ok := extra[key]; ok {
			n, err := strconv.ParseFloat(fmt.Sprint(value), 64)
			if err == nil && !math.IsNaN(n) && !math.IsInf(n, 0) && n >= 0 {
				return n, true
			}
		}
	}
	return 0, false
}
func openAIQuotaHeadroomSnapshotStale(extra map[string]any, now time.Time) bool {
	t, err := parseTime(fmt.Sprint(extra["codex_usage_updated_at"]))
	return err != nil || now.Sub(t) >= openAIQuotaHeadroomSnapshotStaleAfter
}
