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
	resetAt     time.Time
	hasResetAt  bool
	reset       bool
}

// openAICanonicalQuotaWindows 优先读取 codex_5h/codex_7d 规范字段；
// 历史原始字段复用写入端 Normalize 的窗口分类，并将用量与同源窗口重置时间配对。
func openAICanonicalQuotaWindows(extra map[string]any, now time.Time) (window5h, window7d openAICanonicalQuotaWindow) {
	if len(extra) == 0 {
		return window5h, window7d
	}
	readWindow := func(prefix string) openAICanonicalQuotaWindow {
		var w openAICanonicalQuotaWindow
		if used, ok := resolveAccountExtraNumber(extra, "codex_"+prefix+"_used_percent"); ok {
			w.usedPercent = used
			w.hasUsed = true
		}
		if resetAt, ok := openAICodexWindowResetAt(extra, prefix); ok {
			w.resetAt = resetAt
			w.hasResetAt = true
			w.reset = !now.Before(resetAt)
		}
		return w
	}

	window5h = readWindow("5h")
	window7d = readWindow("7d")
	hasCanonical5h := window5h.hasUsed || window5h.hasResetAt
	hasCanonical7d := window7d.hasUsed || window7d.hasResetAt
	if hasCanonical5h && hasCanonical7d {
		return window5h, window7d
	}

	// 使用哨兵指针复用 Normalize 的 primary/secondary 窗口分类，
	// 即使历史账号仅有 reset_at/window_minutes 而缺少 used_percent 也能准确识别 5h/7d 归属。
	primaryTag, secondaryTag := 1, 2
	snapshot := &OpenAICodexUsageSnapshot{
		PrimaryResetAfterSeconds:   &primaryTag,
		SecondaryResetAfterSeconds: &secondaryTag,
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
	raw5hPrefix, raw7dPrefix := "secondary", "primary"
	if normalized.Reset5hSeconds == &primaryTag {
		raw5hPrefix, raw7dPrefix = "primary", "secondary"
	}
	if !hasCanonical5h {
		window5h = readWindow(raw5hPrefix)
	}
	if !hasCanonical7d {
		window7d = readWindow(raw7dPrefix)
	}
	return window5h, window7d
}

// openAISchedulingResetWindowEnd 优先返回未来的规范 Codex 5h 重置时间（兼容 raw-only 规范分类），
// 回退到会话窗口结束时间。
func openAISchedulingResetWindowEnd(account *Account, now time.Time) (time.Time, bool) {
	if account == nil {
		return time.Time{}, false
	}
	window5h, _ := openAICanonicalQuotaWindows(account.Extra, now)
	if window5h.hasResetAt && now.Before(window5h.resetAt) {
		return window5h.resetAt, true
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
