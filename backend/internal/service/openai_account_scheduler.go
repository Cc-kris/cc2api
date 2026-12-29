package service

import (
	"container/heap"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"golang.org/x/sync/singleflight"
)

const (
	openAIAccountScheduleLayerPreviousResponse = "previous_response_id"
	openAIAccountScheduleLayerGuardianParent   = "guardian_parent"
	openAIAccountScheduleLayerSessionSticky    = "session_hash"
	openAIAccountScheduleLayerLoadBalance      = "load_balance"
	openAIAdvancedSchedulerSettingKey          = "openai_advanced_scheduler_enabled"
)

const (
	openAIAdvancedSchedulerSettingCacheTTL  = 5 * time.Second
	openAIAdvancedSchedulerSettingDBTimeout = 2 * time.Second
)

type cachedOpenAIAdvancedSchedulerSetting struct {
	enabled   bool
	expiresAt int64
}

var openAIAdvancedSchedulerSettingCache atomic.Value // *cachedOpenAIAdvancedSchedulerSetting
var openAIAdvancedSchedulerSettingSF singleflight.Group

type OpenAIAccountScheduleRequest struct {
	GroupID                 *int64
	SessionHash             string
	StickyAccountID         int64
	GuardianParentAccountID int64
	PreviousResponseID      string
	PreviousResponseCanMove bool
	Controls                OpenAISchedulerSettings
	UseUpstreamTokenCost    bool
	RequiredCapability      OpenAIEndpointCapability
	StickyPreviousAccountID int64
	RequestedModel          string
	RequiredTransport       OpenAIUpstreamTransport
	RequiredImageCapability OpenAIImagesCapability
	RequireCompact          bool
	ExcludedIDs             map[int64]struct{}
	// PreserveStickyBinding 表示本轮只是尺寸档位溢出：可以命中或使用会话绑定的账号，
	// 但不删除也不改写已有绑定。
	PreserveStickyBinding bool
	RequirePrivacySet     bool
}

type OpenAIAccountScheduleDecision struct {
	Layer               string
	StickyPreviousHit   bool
	StickySessionHit    bool
	CandidateCount      int
	TopK                int
	LatencyMs           int64
	LoadSkew            float64
	SelectedAccountID   int64
	SelectedAccountType string
}

type OpenAIAccountSchedulerMetricsSnapshot struct {
	SelectTotal              int64
	StickyPreviousHitTotal   int64
	StickySessionHitTotal    int64
	LoadBalanceSelectTotal   int64
	AccountSwitchTotal       int64
	SchedulerLatencyMsTotal  int64
	SchedulerLatencyMsAvg    float64
	StickyHitRatio           float64
	AccountSwitchRate        float64
	LoadSkewAvg              float64
	RuntimeStatsAccountCount int
}

type OpenAIAccountScheduler interface {
	Select(ctx context.Context, req OpenAIAccountScheduleRequest) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error)
	ReportResult(accountID int64, success bool, firstTokenMs *int)
	ReportSwitch()
	SnapshotMetrics() OpenAIAccountSchedulerMetricsSnapshot
}

type openAIAccountSchedulerMetrics struct {
	selectTotal            atomic.Int64
	stickyPreviousHitTotal atomic.Int64
	stickySessionHitTotal  atomic.Int64
	stickyHitTotal         atomic.Int64
	loadBalanceSelectTotal atomic.Int64
	accountSwitchTotal     atomic.Int64
	latencyMsTotal         atomic.Int64
	loadSkewMilliTotal     atomic.Int64
}

type openAIAccountLoadPlan struct {
	allCandidates             []openAIAccountCandidateScore
	candidates                []openAIAccountCandidateScore
	staleSnapshotCompactRetry []openAIAccountCandidateScore
	selectionOrder            []openAIAccountCandidateScore
	candidateCount            int
	topK                      int
	loadSkew                  float64
}

func (m *openAIAccountSchedulerMetrics) recordSelect(decision OpenAIAccountScheduleDecision) {
	if m == nil {
		return
	}
	m.selectTotal.Add(1)
	m.latencyMsTotal.Add(decision.LatencyMs)
	m.loadSkewMilliTotal.Add(int64(math.Round(decision.LoadSkew * 1000)))
	if decision.StickyPreviousHit {
		m.stickyPreviousHitTotal.Add(1)
	}
	if decision.StickySessionHit {
		m.stickySessionHitTotal.Add(1)
	}
	if decision.StickyPreviousHit || decision.StickySessionHit {
		m.stickyHitTotal.Add(1)
	}
	if decision.Layer == openAIAccountScheduleLayerLoadBalance {
		m.loadBalanceSelectTotal.Add(1)
	}
}

func (m *openAIAccountSchedulerMetrics) recordSwitch() {
	if m == nil {
		return
	}
	m.accountSwitchTotal.Add(1)
}

type openAIAccountRuntimeStats struct {
	accounts     sync.Map
	accountCount atomic.Int64
}

type openAIAccountRuntimeStat struct {
	errorRateEWMABits atomic.Uint64
	ttftEWMABits      atomic.Uint64
}

func newOpenAIAccountRuntimeStats() *openAIAccountRuntimeStats {
	return &openAIAccountRuntimeStats{}
}

func (s *openAIAccountRuntimeStats) loadOrCreate(accountID int64) *openAIAccountRuntimeStat {
	if value, ok := s.accounts.Load(accountID); ok {
		stat, _ := value.(*openAIAccountRuntimeStat)
		if stat != nil {
			return stat
		}
	}

	stat := &openAIAccountRuntimeStat{}
	stat.ttftEWMABits.Store(math.Float64bits(math.NaN()))
	actual, loaded := s.accounts.LoadOrStore(accountID, stat)
	if !loaded {
		s.accountCount.Add(1)
		return stat
	}
	existing, _ := actual.(*openAIAccountRuntimeStat)
	if existing != nil {
		return existing
	}
	return stat
}

func updateEWMAAtomic(target *atomic.Uint64, sample float64, alpha float64) {
	for {
		oldBits := target.Load()
		oldValue := math.Float64frombits(oldBits)
		newValue := alpha*sample + (1-alpha)*oldValue
		if target.CompareAndSwap(oldBits, math.Float64bits(newValue)) {
			return
		}
	}
}

func (s *openAIAccountRuntimeStats) report(accountID int64, success bool, firstTokenMs *int) {
	if s == nil || accountID <= 0 {
		return
	}
	const alpha = 0.2
	stat := s.loadOrCreate(accountID)

	errorSample := 1.0
	if success {
		errorSample = 0.0
	}
	updateEWMAAtomic(&stat.errorRateEWMABits, errorSample, alpha)

	if firstTokenMs != nil && *firstTokenMs > 0 {
		ttft := float64(*firstTokenMs)
		ttftBits := math.Float64bits(ttft)
		for {
			oldBits := stat.ttftEWMABits.Load()
			oldValue := math.Float64frombits(oldBits)
			if math.IsNaN(oldValue) {
				if stat.ttftEWMABits.CompareAndSwap(oldBits, ttftBits) {
					break
				}
				continue
			}
			newValue := alpha*ttft + (1-alpha)*oldValue
			if stat.ttftEWMABits.CompareAndSwap(oldBits, math.Float64bits(newValue)) {
				break
			}
		}
	}
}

func (s *openAIAccountRuntimeStats) snapshot(accountID int64) (errorRate float64, ttft float64, hasTTFT bool) {
	if s == nil || accountID <= 0 {
		return 0, 0, false
	}
	value, ok := s.accounts.Load(accountID)
	if !ok {
		return 0, 0, false
	}
	stat, _ := value.(*openAIAccountRuntimeStat)
	if stat == nil {
		return 0, 0, false
	}
	errorRate = clamp01(math.Float64frombits(stat.errorRateEWMABits.Load()))
	ttftValue := math.Float64frombits(stat.ttftEWMABits.Load())
	if math.IsNaN(ttftValue) {
		return errorRate, 0, false
	}
	return errorRate, ttftValue, true
}

func (s *openAIAccountRuntimeStats) size() int {
	if s == nil {
		return 0
	}
	return int(s.accountCount.Load())
}

type defaultOpenAIAccountScheduler struct {
	service *OpenAIGatewayService
	metrics openAIAccountSchedulerMetrics
	stats   *openAIAccountRuntimeStats
}

type openAIStickyEscapeConfig struct {
	enabled   bool
	ttftMs    float64
	errorRate float64
}

func newDefaultOpenAIAccountScheduler(service *OpenAIGatewayService, stats *openAIAccountRuntimeStats) OpenAIAccountScheduler {
	if stats == nil {
		stats = newOpenAIAccountRuntimeStats()
	}
	return &defaultOpenAIAccountScheduler{
		service: service,
		stats:   stats,
	}
}

func (s *defaultOpenAIAccountScheduler) Select(
	ctx context.Context,
	req OpenAIAccountScheduleRequest,
) (selection *AccountSelectionResult, decision OpenAIAccountScheduleDecision, err error) {
	if !req.RequirePrivacySet && s != nil && s.service != nil && s.service.openAIGroupRequiresPrivacySet(ctx, req.GroupID) {
		req.RequirePrivacySet = true
	}
	start := time.Now()
	// 命名返回值保证 defer 写入的耗时同时返回给调用方。
	defer func() {
		decision.LatencyMs = time.Since(start).Milliseconds()
		s.metrics.recordSelect(decision)
	}()

	req.Controls = s.service.schedulerControls(ctx)
	ctx = withOpenAIImageSizeStickyAccount(withOpenAIImageSizeStickyAccount(ctx, req.StickyAccountID), req.StickyPreviousAccountID)
	// Weighted mode skips the hard sticky layer, but stale bindings still need
	// authorization and cleanup even when the current pool is empty.
	if req.Controls.StickyWeighted && req.StickyAccountID > 0 {
		sticky, err := s.service.getSchedulableAccount(ctx, req.StickyAccountID)
		if err != nil || !s.service.openAIAccountMatchesCurrentGroup(ctx, sticky, req.GroupID) {
			if !req.PreserveStickyBinding {
				_ = s.service.deleteStickySessionAccountID(ctx, req.GroupID, req.SessionHash)
			}
			req.StickyAccountID = 0
		}
	}
	previousResponseID := strings.TrimSpace(req.PreviousResponseID)
	if req.Controls.StickyWeighted && req.PreviousResponseCanMove && previousResponseID != "" {
		req.StickyPreviousAccountID, _ = s.service.getOpenAIWSStateStore().GetResponseAccount(ctx, derefGroupID(req.GroupID), previousResponseID)
	}
	if previousResponseID != "" && (!req.Controls.StickyWeighted || !req.PreviousResponseCanMove) {
		selection, err := s.service.SelectAccountByPreviousResponseID(
			ctx,
			req.GroupID,
			previousResponseID,
			req.RequestedModel,
			req.ExcludedIDs,
			req.RequireCompact,
		)
		if err != nil {
			return nil, decision, err
		}
		if selection != nil && selection.Account != nil {
			selectedCtx := withOpenAIImageSizeStickyAccount(ctx, selection.Account.ID)
			if s.costPreferenceEnabled(req) {
				selection, err = s.service.confirmOpenAISelection(selectedCtx, req, selection)
				if err != nil {
					return nil, decision, err
				}
			} else if !s.service.openAIAccountMatchesCurrentGroup(ctx, selection.Account, req.GroupID) || !s.isAccountTransportCompatible(selection.Account, req.RequiredTransport) || !s.isAccountRequestCompatible(selectedCtx, selection.Account, req) {
				if selection.ReleaseFunc != nil {
					selection.ReleaseFunc()
				}
				selection = nil
			}
		}
		if selection != nil && selection.Account != nil {
			decision.Layer = openAIAccountScheduleLayerPreviousResponse
			decision.StickyPreviousHit = true
			decision.SelectedAccountID = selection.Account.ID
			decision.SelectedAccountType = selection.Account.Type
			if req.SessionHash != "" && !req.PreserveStickyBinding {
				_ = s.service.BindStickySession(ctx, req.GroupID, req.SessionHash, selection.Account.ID)
			}
			return selection, decision, nil
		}
	}

	if req.GuardianParentAccountID > 0 {
		parentReq := req
		parentReq.StickyAccountID = req.GuardianParentAccountID
		parentReq.PreserveStickyBinding = true
		selection, _, err := s.selectBySessionHash(ctx, parentReq)
		if err != nil {
			return nil, decision, err
		}
		if selection != nil && selection.Account != nil {
			decision.Layer = openAIAccountScheduleLayerGuardianParent
			decision.StickySessionHit = true
			decision.SelectedAccountID = selection.Account.ID
			decision.SelectedAccountType = selection.Account.Type
			return selection, decision, nil
		}
	}

	if !req.Controls.StickyWeighted {
		selection, escapedSticky, err := s.selectBySessionHash(ctx, req)
		if err != nil {
			return nil, decision, err
		}
		if selection != nil && selection.Account != nil {
			decision.Layer = openAIAccountScheduleLayerSessionSticky
			decision.StickySessionHit = true
			decision.SelectedAccountID = selection.Account.ID
			decision.SelectedAccountType = selection.Account.Type
			return selection, decision, nil
		}
		if escapedSticky {
			// 健康度逃逸：本次使用负载均衡账号，但不改写已有会话绑定。
			req.PreserveStickyBinding = true
		}
	}

	selection, candidateCount, topK, loadSkew, err := s.selectByLoadBalance(ctx, req)
	decision.Layer = openAIAccountScheduleLayerLoadBalance
	decision.CandidateCount = candidateCount
	decision.TopK = topK
	decision.LoadSkew = loadSkew
	if err != nil {
		return nil, decision, err
	}
	if selection != nil && selection.Account != nil {
		decision.SelectedAccountID = selection.Account.ID
		decision.SelectedAccountType = selection.Account.Type
		if req.Controls.StickyWeighted {
			decision.StickyPreviousHit = req.StickyPreviousAccountID > 0 && selection.Account.ID == req.StickyPreviousAccountID
			decision.StickySessionHit = req.StickyAccountID > 0 && selection.Account.ID == req.StickyAccountID
		}
	}
	return selection, decision, nil
}

func (s *defaultOpenAIAccountScheduler) selectBySessionHash(
	ctx context.Context,
	req OpenAIAccountScheduleRequest,
) (*AccountSelectionResult, bool, error) {
	sessionHash := strings.TrimSpace(req.SessionHash)
	if (sessionHash == "" && req.StickyAccountID <= 0) || s == nil || s.service == nil {
		return nil, false, nil
	}
	if req.StickyAccountID <= 0 && s.service.cache == nil {
		return nil, false, nil
	}

	accountID := req.StickyAccountID
	clearBinding := func() {
		if !req.PreserveStickyBinding && sessionHash != "" {
			_ = s.service.deleteStickySessionAccountID(ctx, req.GroupID, sessionHash)
		}
	}
	if accountID <= 0 {
		var err error
		accountID, err = s.service.getStickySessionAccountID(ctx, req.GroupID, sessionHash)
		if err != nil || accountID <= 0 {
			return nil, false, nil
		}
	}
	if accountID <= 0 {
		return nil, false, nil
	}
	if req.ExcludedIDs != nil {
		if _, excluded := req.ExcludedIDs[accountID]; excluded {
			return nil, false, nil
		}
	}
	ctx = withOpenAIImageSizeStickyAccount(ctx, accountID)

	account, err := s.service.getSchedulableAccount(ctx, accountID)
	if err != nil {
		if errors.Is(err, ErrAccountNotFound) {
			clearBinding()
			return nil, false, nil
		}
		rememberOpenAISelectionFailure(ctx, err)
		return nil, false, fmt.Errorf("recheck OpenAI selection: %w", err)
	}
	if account == nil {
		clearBinding()
		return nil, false, nil
	}
	if shouldClearStickySession(account, req.RequestedModel) || !account.IsOpenAI() || !account.IsSchedulable() {
		clearBinding()
		return nil, false, nil
	}
	if paused, reason := shouldAutoPauseOpenAIAccountByQuota(ctx, account); paused {
		logOpenAIAccountAutoPausedByQuota(ctx, account, reason)
		return nil, false, nil
	}
	if !s.service.openAIAccountMatchesCurrentGroup(ctx, account, req.GroupID) || !s.isAccountRequestCompatible(ctx, account, req) {
		clearBinding()
		return nil, false, nil
	}
	if !s.isAccountTransportCompatible(account, req.RequiredTransport) {
		clearBinding()
		return nil, false, nil
	}
	account, err = s.service.recheckSelectedOpenAIAccountFromDBWithError(ctx, account, req.RequestedModel, req.RequireCompact)
	if err != nil {
		rememberOpenAISelectionFailure(ctx, err)
		return nil, false, fmt.Errorf("recheck OpenAI selection: %w", err)
	}
	if account == nil || !s.service.openAIAccountMatchesCurrentGroup(ctx, account, req.GroupID) || !s.isAccountTransportCompatible(account, req.RequiredTransport) || !s.isAccountRequestCompatible(ctx, account, req) {
		clearBinding()
		return nil, false, nil
	}
	escapeCfg := s.service.openAIStickyEscapeConfig()
	if reason, errorRate, ttft, shouldEscape := s.shouldEscapeStickyAccount(accountID, escapeCfg); shouldEscape {
		slog.Info("sticky_escape_triggered",
			"account_id", accountID,
			"reason", reason,
			"error_rate", errorRate,
			"ttft", ttft,
		)
		return nil, true, nil
	}

	result, acquireErr := s.service.tryAcquireAccountSlot(ctx, accountID, account.Concurrency)
	if acquireErr == nil && result != nil && result.Acquired {
		selection := &AccountSelectionResult{Account: account, Acquired: true, ReleaseFunc: result.ReleaseFunc}
		if s.costPreferenceEnabled(req) {
			selection, acquireErr = s.service.confirmOpenAISelection(ctx, req, selection)
			if selection == nil || acquireErr != nil {
				if selection != nil && selection.ReleaseFunc != nil {
					selection.ReleaseFunc()
				}
				return nil, false, acquireErr
			}
		}
		if !req.PreserveStickyBinding && sessionHash != "" {
			_ = s.service.refreshStickySessionTTL(ctx, req.GroupID, sessionHash, s.service.openAIWSSessionStickyTTL())
		}
		return selection, false, nil
	}

	cfg := s.service.schedulingConfig()
	// WaitPlan.MaxConcurrency 使用 Concurrency（非 EffectiveLoadFactor），因为 WaitPlan 控制的是 Redis 实际并发槽位等待。
	if s.service.concurrencyService != nil {
		if escapeCfg.enabled && acquireErr == nil && result != nil && !result.Acquired {
			errorRate, ttft, _ := s.stats.snapshot(accountID)
			slog.Info("sticky_escape_triggered",
				"account_id", accountID,
				"reason", "concurrency_full",
				"error_rate", errorRate,
				"ttft", ttft,
			)
			return nil, true, nil
		}
		// 尺寸档位溢出（PreserveStickyBinding）时与 legacy 路径对齐：粘性账号排队已满则本请求溢出，交给负载均衡，且不改写会话绑定。
		// 普通请求保持原有粘性等待语义（见 SessionStickyBusyKeepsSticky）。
		// 尺寸档位轮次内与 legacy 溢出语义一致：首轮粘性账号排队已满也溢出到后续层级，
		// 否则受限账号永远轮不到（PreserveStickyBinding 只在后续轮次才为真）。
		if req.PreserveStickyBinding || hasOpenAIImageSizePass(ctx) {
			waitingCount, _ := s.service.concurrencyService.GetAccountWaitingCount(ctx, accountID)
			if waitingCount >= cfg.StickySessionMaxWaiting {
				return nil, false, nil
			}
		}
		return &AccountSelectionResult{
			Account: account,
			WaitPlan: &AccountWaitPlan{
				AccountID:      accountID,
				MaxConcurrency: account.Concurrency,
				Timeout:        cfg.StickySessionWaitTimeout,
				MaxWaiting:     cfg.StickySessionMaxWaiting,
			},
		}, false, nil
	}
	return nil, false, nil
}

func (s *defaultOpenAIAccountScheduler) shouldEscapeStickyAccount(accountID int64, cfg openAIStickyEscapeConfig) (reason string, errorRate float64, ttft float64, shouldEscape bool) {
	if !cfg.enabled || s == nil || s.stats == nil || accountID <= 0 {
		return "", 0, 0, false
	}
	errorRate, ttft, hasTTFT := s.stats.snapshot(accountID)
	if hasTTFT && ttft > cfg.ttftMs {
		return "ttft", errorRate, ttft, true
	}
	if errorRate > cfg.errorRate {
		return "error_rate", errorRate, ttft, true
	}
	return "", errorRate, ttft, false
}

type openAIAccountCandidateScore struct {
	account   *Account
	loadInfo  *AccountLoadInfo
	score     float64
	errorRate float64
	ttft      float64
	hasTTFT   bool
}

type openAIAccountCandidateHeap []openAIAccountCandidateScore

func (h openAIAccountCandidateHeap) Len() int {
	return len(h)
}

func (h openAIAccountCandidateHeap) Less(i, j int) bool {
	// 最小堆根节点保存“最差”候选，便于 O(log k) 维护 topK。
	return isOpenAIAccountCandidateBetter(h[j], h[i])
}

func (h openAIAccountCandidateHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
}

func (h *openAIAccountCandidateHeap) Push(x any) {
	candidate, ok := x.(openAIAccountCandidateScore)
	if !ok {
		panic("openAIAccountCandidateHeap: invalid element type")
	}
	*h = append(*h, candidate)
}

func (h *openAIAccountCandidateHeap) Pop() any {
	old := *h
	n := len(old)
	last := old[n-1]
	*h = old[:n-1]
	return last
}

func isOpenAIAccountCandidateBetter(left openAIAccountCandidateScore, right openAIAccountCandidateScore) bool {
	if left.score != right.score {
		return left.score > right.score
	}
	if left.account.Priority != right.account.Priority {
		return left.account.Priority < right.account.Priority
	}
	if left.loadInfo.LoadRate != right.loadInfo.LoadRate {
		return left.loadInfo.LoadRate < right.loadInfo.LoadRate
	}
	if left.loadInfo.WaitingCount != right.loadInfo.WaitingCount {
		return left.loadInfo.WaitingCount < right.loadInfo.WaitingCount
	}
	return left.account.ID < right.account.ID
}

func selectTopKOpenAICandidates(candidates []openAIAccountCandidateScore, topK int) []openAIAccountCandidateScore {
	if len(candidates) == 0 {
		return nil
	}
	if topK <= 0 {
		topK = 1
	}
	if topK >= len(candidates) {
		ranked := append([]openAIAccountCandidateScore(nil), candidates...)
		sort.Slice(ranked, func(i, j int) bool {
			return isOpenAIAccountCandidateBetter(ranked[i], ranked[j])
		})
		return ranked
	}

	best := make(openAIAccountCandidateHeap, 0, topK)
	for _, candidate := range candidates {
		if len(best) < topK {
			heap.Push(&best, candidate)
			continue
		}
		if isOpenAIAccountCandidateBetter(candidate, best[0]) {
			best[0] = candidate
			heap.Fix(&best, 0)
		}
	}

	ranked := make([]openAIAccountCandidateScore, len(best))
	copy(ranked, best)
	sort.Slice(ranked, func(i, j int) bool {
		return isOpenAIAccountCandidateBetter(ranked[i], ranked[j])
	})
	return ranked
}

type openAISelectionRNG struct {
	state uint64
}

func newOpenAISelectionRNG(seed uint64) openAISelectionRNG {
	if seed == 0 {
		seed = 0x9e3779b97f4a7c15
	}
	return openAISelectionRNG{state: seed}
}

func (r *openAISelectionRNG) nextUint64() uint64 {
	// xorshift64*
	x := r.state
	x ^= x >> 12
	x ^= x << 25
	x ^= x >> 27
	r.state = x
	return x * 2685821657736338717
}

func (r *openAISelectionRNG) nextFloat64() float64 {
	// [0,1)
	return float64(r.nextUint64()>>11) / (1 << 53)
}

func deriveOpenAISelectionSeed(req OpenAIAccountScheduleRequest) uint64 {
	hasher := fnv.New64a()
	writeValue := func(value string) {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			return
		}
		_, _ = hasher.Write([]byte(trimmed))
		_, _ = hasher.Write([]byte{0})
	}

	writeValue(req.SessionHash)
	writeValue(req.PreviousResponseID)
	writeValue(req.RequestedModel)
	if req.GroupID != nil {
		_, _ = hasher.Write([]byte(strconv.FormatInt(*req.GroupID, 10)))
	}

	seed := hasher.Sum64()
	// 对“无会话锚点”的纯负载均衡请求引入时间熵，避免固定命中同一账号。
	if strings.TrimSpace(req.SessionHash) == "" && strings.TrimSpace(req.PreviousResponseID) == "" {
		seed ^= uint64(time.Now().UnixNano())
	}
	if seed == 0 {
		seed = uint64(time.Now().UnixNano()) ^ 0x9e3779b97f4a7c15
	}
	return seed
}

func buildOpenAIWeightedSelectionOrder(
	candidates []openAIAccountCandidateScore,
	req OpenAIAccountScheduleRequest,
) []openAIAccountCandidateScore {
	if len(candidates) <= 1 {
		return append([]openAIAccountCandidateScore(nil), candidates...)
	}

	pool := append([]openAIAccountCandidateScore(nil), candidates...)
	weights := make([]float64, len(pool))
	minScore := pool[0].score
	for i := 1; i < len(pool); i++ {
		if pool[i].score < minScore {
			minScore = pool[i].score
		}
	}
	for i := range pool {
		// 将 top-K 分值平移到正区间，避免“单一最高分账号”长期垄断。
		weight := (pool[i].score - minScore) + 1.0
		if math.IsNaN(weight) || math.IsInf(weight, 0) || weight <= 0 {
			weight = 1.0
		}
		weights[i] = weight
	}

	order := make([]openAIAccountCandidateScore, 0, len(pool))
	rng := newOpenAISelectionRNG(deriveOpenAISelectionSeed(req))
	for len(pool) > 0 {
		total := 0.0
		for _, w := range weights {
			total += w
		}

		selectedIdx := 0
		if total > 0 {
			r := rng.nextFloat64() * total
			acc := 0.0
			for i, w := range weights {
				acc += w
				if r <= acc {
					selectedIdx = i
					break
				}
			}
		} else {
			selectedIdx = int(rng.nextUint64() % uint64(len(pool)))
		}

		order = append(order, pool[selectedIdx])
		pool = append(pool[:selectedIdx], pool[selectedIdx+1:]...)
		weights = append(weights[:selectedIdx], weights[selectedIdx+1:]...)
	}
	return order
}

func (s *defaultOpenAIAccountScheduler) buildOpenAIAccountLoadPlan(
	req OpenAIAccountScheduleRequest,
	filtered []*Account,
	loadMap map[int64]*AccountLoadInfo,
) openAIAccountLoadPlan {
	allCandidates := make([]openAIAccountCandidateScore, 0, len(filtered))
	for _, account := range filtered {
		loadInfo := loadMap[account.ID]
		if loadInfo == nil {
			loadInfo = &AccountLoadInfo{AccountID: account.ID}
		}
		errorRate, ttft, hasTTFT := 0.0, 0.0, false
		if s.stats != nil {
			errorRate, ttft, hasTTFT = s.stats.snapshot(account.ID)
		}
		allCandidates = append(allCandidates, openAIAccountCandidateScore{
			account:   account,
			loadInfo:  loadInfo,
			errorRate: errorRate,
			ttft:      ttft,
			hasTTFT:   hasTTFT,
		})
	}

	candidates := allCandidates
	staleSnapshotCompactRetry := make([]openAIAccountCandidateScore, 0, len(allCandidates))
	if req.RequireCompact {
		candidates = make([]openAIAccountCandidateScore, 0, len(allCandidates))
		for _, candidate := range allCandidates {
			if openAICompactSupportTier(candidate.account) == 0 {
				staleSnapshotCompactRetry = append(staleSnapshotCompactRetry, candidate)
				continue
			}
			candidates = append(candidates, candidate)
		}
	}

	plan := openAIAccountLoadPlan{
		allCandidates:             allCandidates,
		candidates:                candidates,
		staleSnapshotCompactRetry: staleSnapshotCompactRetry,
		candidateCount:            len(candidates),
	}
	if len(candidates) == 0 {
		plan.selectionOrder = s.buildOpenAISelectionOrder(req, plan)
		return plan
	}

	minPriority, maxPriority := candidates[0].account.Priority, candidates[0].account.Priority
	maxWaiting := 1
	loadRateSum := 0.0
	loadRateSumSquares := 0.0
	minTTFT, maxTTFT := 0.0, 0.0
	hasTTFTSample := false
	now := time.Now()
	minReset, maxReset := time.Duration(0), time.Duration(0)
	hasReset := false
	for _, candidate := range candidates {
		if end, ok := openAISchedulingResetWindowEnd(candidate.account, now); ok {
			remaining := end.Sub(now)
			if !hasReset {
				minReset, maxReset = remaining, remaining
				hasReset = true
			} else {
				if remaining < minReset {
					minReset = remaining
				}
				if remaining > maxReset {
					maxReset = remaining
				}
			}
		}
		if candidate.account.Priority < minPriority {
			minPriority = candidate.account.Priority
		}
		if candidate.account.Priority > maxPriority {
			maxPriority = candidate.account.Priority
		}
		if candidate.loadInfo.WaitingCount > maxWaiting {
			maxWaiting = candidate.loadInfo.WaitingCount
		}
		if candidate.hasTTFT && candidate.ttft > 0 {
			if !hasTTFTSample {
				minTTFT, maxTTFT = candidate.ttft, candidate.ttft
				hasTTFTSample = true
			} else {
				if candidate.ttft < minTTFT {
					minTTFT = candidate.ttft
				}
				if candidate.ttft > maxTTFT {
					maxTTFT = candidate.ttft
				}
			}
		}
		loadRate := float64(candidate.loadInfo.LoadRate)
		loadRateSum += loadRate
		loadRateSumSquares += loadRate * loadRate
	}
	plan.loadSkew = calcLoadSkewByMoments(loadRateSum, loadRateSumSquares, len(candidates))

	weights := req.Controls.weights(s.service.openAIWSSchedulerWeights())
	var costAdjustments map[int64]float64
	if req.UseUpstreamTokenCost && weights.UpstreamCost > 0 {
		costAdjustments = openAIUpstreamCostAdjustments(candidates, now, req.Controls.OAuthSchedulingRateMultiplier)
	}
	for i := range candidates {
		item := &candidates[i]
		priorityFactor := 1.0
		if maxPriority > minPriority {
			priorityFactor = 1 - float64(item.account.Priority-minPriority)/float64(maxPriority-minPriority)
		}
		loadFactor := 1 - clamp01(float64(item.loadInfo.LoadRate)/100.0)
		queueFactor := 1 - clamp01(float64(item.loadInfo.WaitingCount)/float64(maxWaiting))
		errorFactor := 1 - clamp01(item.errorRate)
		ttftFactor := 0.5
		if item.hasTTFT && hasTTFTSample && maxTTFT > minTTFT {
			ttftFactor = 1 - clamp01((item.ttft-minTTFT)/(maxTTFT-minTTFT))
		}

		resetFactor := 0.0
		if hasReset {
			if end, ok := openAISchedulingResetWindowEnd(item.account, now); ok {
				resetFactor = 1
				if maxReset > minReset {
					resetFactor = 1 - clamp01(float64(end.Sub(now)-minReset)/float64(maxReset-minReset))
				}
			}
		}
		item.score = weights.Priority*priorityFactor +
			weights.Load*loadFactor +
			weights.Queue*queueFactor +
			weights.ErrorRate*errorFactor +
			weights.TTFT*ttftFactor + weights.Reset*resetFactor + weights.QuotaHeadroom*openAIQuotaHeadroomFactor(item.account, now)
		if adjustment := costAdjustments[item.account.ID]; adjustment != 0 {
			item.score += weights.UpstreamCost * adjustment
		}
		if req.Controls.StickyWeighted {
			if req.PreviousResponseCanMove && item.account.ID == req.StickyPreviousAccountID {
				item.score += overrideSchedulerNumber(req.Controls.PreviousResponse, 1)
			}
			if item.account.ID == req.StickyAccountID {
				item.score += overrideSchedulerNumber(req.Controls.SessionSticky, 1)
			}
		}
	}
	plan.candidates = candidates

	plan.topK = int(overrideSchedulerNumber(req.Controls.LBTopK, float64(s.service.openAIWSLBTopK())))
	if plan.topK > len(candidates) {
		plan.topK = len(candidates)
	}
	if plan.topK <= 0 {
		plan.topK = 1
	}

	plan.selectionOrder = s.buildOpenAISelectionOrder(req, plan)
	return plan
}

func (s *defaultOpenAIAccountScheduler) buildOpenAISelectionOrder(
	req OpenAIAccountScheduleRequest,
	plan openAIAccountLoadPlan,
) []openAIAccountCandidateScore {
	rankPool := func(pool []openAIAccountCandidateScore) []openAIAccountCandidateScore {
		if len(pool) == 0 || plan.topK <= 0 {
			return nil
		}
		groupTopK := plan.topK
		if groupTopK > len(pool) {
			groupTopK = len(pool)
		}
		ranked := selectTopKOpenAICandidates(pool, groupTopK)
		return buildOpenAIWeightedSelectionOrder(ranked, req)
	}

	buildSelectionOrder := func(pool []openAIAccountCandidateScore) []openAIAccountCandidateScore {
		if !req.Controls.SubscriptionPriority {
			return rankPool(pool)
		}
		subscription, regular := make([]openAIAccountCandidateScore, 0, len(pool)), make([]openAIAccountCandidateScore, 0, len(pool))
		for _, candidate := range pool {
			plan := candidate.account.EffectiveOpenAIPlanType()
			if candidate.account.IsOpenAIOAuth() && plan != "" && plan != "free" && plan != "abnormal" {
				subscription = append(subscription, candidate)
			} else {
				regular = append(regular, candidate)
			}
		}
		return append(rankPool(subscription), rankPool(regular)...)
	}
	if req.RequireCompact {
		supported := make([]openAIAccountCandidateScore, 0, len(plan.candidates))
		unknown := make([]openAIAccountCandidateScore, 0, len(plan.candidates))
		for _, candidate := range plan.candidates {
			switch openAICompactSupportTier(candidate.account) {
			case 2:
				supported = append(supported, candidate)
			case 1:
				unknown = append(unknown, candidate)
			}
		}
		selectionOrder := make([]openAIAccountCandidateScore, 0, len(plan.allCandidates))
		selectionOrder = append(selectionOrder, buildSelectionOrder(supported)...)
		selectionOrder = append(selectionOrder, buildSelectionOrder(unknown)...)
		if len(plan.staleSnapshotCompactRetry) > 0 && s.service.schedulerSnapshot != nil {
			selectionOrder = append(selectionOrder, sortOpenAICompactRetryCandidates(plan.staleSnapshotCompactRetry)...)
		}
		return selectionOrder
	}

	return buildSelectionOrder(plan.candidates)
}

func sortOpenAICompactRetryCandidates(pool []openAIAccountCandidateScore) []openAIAccountCandidateScore {
	if len(pool) == 0 {
		return nil
	}
	ordered := append([]openAIAccountCandidateScore(nil), pool...)
	sort.SliceStable(ordered, func(i, j int) bool {
		a, b := ordered[i], ordered[j]
		if a.account.Priority != b.account.Priority {
			return a.account.Priority < b.account.Priority
		}
		if a.loadInfo.LoadRate != b.loadInfo.LoadRate {
			return a.loadInfo.LoadRate < b.loadInfo.LoadRate
		}
		if a.loadInfo.WaitingCount != b.loadInfo.WaitingCount {
			return a.loadInfo.WaitingCount < b.loadInfo.WaitingCount
		}
		switch {
		case a.account.LastUsedAt == nil && b.account.LastUsedAt != nil:
			return true
		case a.account.LastUsedAt != nil && b.account.LastUsedAt == nil:
			return false
		case a.account.LastUsedAt == nil && b.account.LastUsedAt == nil:
			return false
		default:
			return a.account.LastUsedAt.Before(*b.account.LastUsedAt)
		}
	})
	return ordered
}

func (s *defaultOpenAIAccountScheduler) costPreferenceEnabled(req OpenAIAccountScheduleRequest) bool {
	return req.UseUpstreamTokenCost && req.Controls.weights(s.service.openAIWSSchedulerWeights()).UpstreamCost > 0
}

// A preference is not authorization. GetByID loads memberships as well as
// credentials; an empty membership on that row is not a legacy cache miss.
func (s *OpenAIGatewayService) freshOpenAIPreferenceCandidate(ctx context.Context, req OpenAIAccountScheduleRequest, id int64) (*Account, error) {
	if err := reserveOpenAISelectionAttempt(ctx, true); err != nil {
		return nil, err
	}
	if s.accountRepo == nil {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	a, err := s.accountRepo.GetByID(ctx, id)
	if err != nil {
		if errors.Is(err, ErrAccountNotFound) {
			return nil, nil
		}
		return nil, err
	}
	if a == nil || a.ID != id || !a.IsOpenAI() {
		return nil, nil
	}
	if !s.openAISimplePlatformPool(ctx, req.GroupID) && !openAIStickyAccountMatchesGroup(a, req.GroupID) {
		return nil, nil
	}
	if s.validateOpenAIDBAccount(ctx, a, req.RequestedModel, req.RequireCompact) == nil || !profitControlAdmitsAccount(ctx, a, profitGateFromContext(ctx)) {
		return nil, nil
	}
	checker := defaultOpenAIAccountScheduler{service: s}
	if !checker.isAccountTransportCompatible(a, req.RequiredTransport) || !checker.isAccountRequestCompatible(ctx, a, req) {
		return nil, nil
	}
	return a, nil
}

// Takes ownership of selection's slot. Only a successful return transfers it
// back to the caller; a changed limit requires releasing before reacquiring.
func (s *OpenAIGatewayService) confirmOpenAISelection(ctx context.Context, req OpenAIAccountScheduleRequest, selection *AccountSelectionResult) (*AccountSelectionResult, error) {
	fresh, err := s.freshOpenAIPreferenceCandidate(ctx, req, selection.Account.ID)
	if err != nil {
		if selection.ReleaseFunc != nil {
			selection.ReleaseFunc()
		}
		return nil, fmt.Errorf("confirm OpenAI selection: %w", err)
	}
	if fresh == nil || ctx.Err() != nil || (selection.Acquired && fresh.Concurrency != selection.Account.Concurrency) {
		if selection.ReleaseFunc != nil {
			selection.ReleaseFunc()
		}
		if fresh == nil || ctx.Err() != nil {
			return nil, ctx.Err()
		}
		slot, err := s.tryAcquireAccountSlot(ctx, fresh.ID, fresh.Concurrency)
		if err != nil || slot == nil || !slot.Acquired {
			return nil, err
		}
		selection.ReleaseFunc = slot.ReleaseFunc
	}
	selection.Account = fresh
	if selection.WaitPlan != nil {
		selection.WaitPlan.MaxConcurrency = fresh.Concurrency
	}
	return selection, nil
}

func (s *defaultOpenAIAccountScheduler) tryAcquireOpenAISelectionOrder(
	ctx context.Context,
	req OpenAIAccountScheduleRequest,
	selectionOrder []openAIAccountCandidateScore,
) (*AccountSelectionResult, bool, error) {
	compactBlocked := false
	for i := 0; i < len(selectionOrder); i++ {
		candidate := selectionOrder[i]
		fresh := s.service.resolveFreshSchedulableOpenAIAccount(ctx, candidate.account, req.RequestedModel, false)
		if fresh == nil || !s.service.openAIAccountMatchesCurrentGroup(ctx, fresh, req.GroupID) || !s.isAccountTransportCompatible(fresh, req.RequiredTransport) || !s.isAccountRequestCompatible(ctx, fresh, req) {
			continue
		}
		preferCost := s.costPreferenceEnabled(req)
		if !preferCost {
			var recheckErr error
			fresh, recheckErr = s.service.recheckSelectedOpenAIAccountFromDBWithError(ctx, fresh, req.RequestedModel, false)
			if recheckErr != nil {
				return nil, compactBlocked, fmt.Errorf("recheck OpenAI selection: %w", recheckErr)
			}
			if fresh == nil || !s.service.openAIAccountMatchesCurrentGroup(ctx, fresh, req.GroupID) || !s.isAccountTransportCompatible(fresh, req.RequiredTransport) || !s.isAccountRequestCompatible(ctx, fresh, req) {
				continue
			}
			if req.RequireCompact && openAICompactSupportTier(fresh) == 0 {
				compactBlocked = true
				continue
			}
		}
		result, acquireErr := s.service.tryAcquireAccountSlot(ctx, fresh.ID, fresh.Concurrency)
		if acquireErr != nil {
			return nil, compactBlocked, acquireErr
		}
		if result != nil && result.Acquired {
			selection := &AccountSelectionResult{Account: fresh, Acquired: true, ReleaseFunc: result.ReleaseFunc}
			if preferCost {
				selection, acquireErr = s.service.confirmOpenAISelection(ctx, req, selection)
				if acquireErr != nil {
					return nil, compactBlocked, acquireErr
				}
				if selection == nil {
					continue
				}
				fresh = selection.Account
			}
			if req.SessionHash != "" && req.PreserveStickyBinding {
				// 尺寸档位溢出：使用账号但不改写会话已有绑定。
			} else if req.SessionHash != "" && req.Controls.StickyWeighted {
				// Opt-in soft affinity must not be turned back into a hard Redis claim.
				// Keep the existing claim/race protection unchanged for the default mode.
				if bindErr := s.service.BindStickySession(ctx, req.GroupID, req.SessionHash, fresh.ID); bindErr != nil {
					if selection.ReleaseFunc != nil {
						selection.ReleaseFunc()
					}
					return nil, compactBlocked, bindErr
				}
			} else if req.SessionHash != "" {
				boundAccountID, claimed, claimErr := s.service.claimStickySessionAccountID(ctx, req.GroupID, req.SessionHash, fresh.ID, s.service.openAIWSSessionStickyTTL())
				if claimErr != nil {
					if selection.ReleaseFunc != nil {
						selection.ReleaseFunc()
					}
					return nil, compactBlocked, claimErr
				}
				if !claimed && boundAccountID > 0 && boundAccountID != fresh.ID {
					if selection.ReleaseFunc != nil {
						selection.ReleaseFunc()
					}
					boundSelection, _, selectErr := s.selectBySessionHash(ctx, req)
					if selectErr != nil {
						return nil, compactBlocked, selectErr
					}
					if boundSelection != nil && boundSelection.Account != nil {
						return boundSelection, compactBlocked, nil
					}
					continue
				}
			}
			return selection, compactBlocked, nil
		}
	}
	return nil, compactBlocked, nil
}

func (s *defaultOpenAIAccountScheduler) selectByLoadBalance(
	ctx context.Context,
	req OpenAIAccountScheduleRequest,
) (*AccountSelectionResult, int, int, float64, error) {
	accounts, err := s.service.listSchedulableAccounts(ctx, req.GroupID)
	if err != nil {
		return nil, 0, 0, 0, err
	}
	if len(accounts) == 0 {
		slog.Warn("openai_scheduler_no_available_accounts", "pool", 0, "group_id", derefGroupID(req.GroupID), "model", req.RequestedModel)
		return nil, 0, 0, 0, noAvailableOpenAISelectionError(req.RequestedModel, false)
	}

	var exclusions map[string]int
	countExclusion := func(reason string) {
		if exclusions == nil {
			exclusions = make(map[string]int)
		}
		exclusions[reason]++
	}
	filtered := make([]*Account, 0, len(accounts))
	loadReq := make([]AccountWithConcurrency, 0, len(accounts))
	for i := range accounts {
		account := &accounts[i]
		if req.ExcludedIDs != nil {
			if _, excluded := req.ExcludedIDs[account.ID]; excluded {
				countExclusion("excluded")
				continue
			}
		}
		if !account.IsSchedulable() {
			countExclusion("not_schedulable")
			continue
		}
		if !account.IsOpenAI() {
			countExclusion("platform_mismatch")
			continue
		}
		if s.service.isOpenAIAccountRequestRuntimeBlocked(account, req.RequestedModel) {
			countExclusion("runtime_blocked")
			continue
		}
		// require_privacy_set is a group-scoped eligibility gate. Do not mutate the
		// shared account: another group may intentionally allow accounts whose
		// upstream privacy setting has not been confirmed.
		// Select already resolved the group requirement into req.
		if req.RequirePrivacySet && !account.IsPrivacySet() {
			countExclusion("privacy_not_set")
			continue
		}
		if compatible, reason := s.isAccountRequestCompatibleReason(ctx, account, req); !compatible {
			countExclusion(reason)
			continue
		}
		if !s.isAccountTransportCompatible(account, req.RequiredTransport) {
			countExclusion("transport_incompatible")
			continue
		}
		filtered = append(filtered, account)
		loadReq = append(loadReq, AccountWithConcurrency{
			ID:             account.ID,
			MaxConcurrency: account.EffectiveLoadFactor(),
		})
	}
	if len(filtered) == 0 {
		slog.Warn("openai_scheduler_no_available_accounts", "pool", len(accounts), "filtered", exclusions, "group_id", derefGroupID(req.GroupID), "model", req.RequestedModel)
		return nil, 0, 0, 0, openAISelectionModelCooldownErrorWithContext(ctx, noAvailableOpenAISelectionError(req.RequestedModel, false), accounts, req.RequestedModel, req.RequireCompact, req.ExcludedIDs)
	}

	loadMap := map[int64]*AccountLoadInfo{}
	if s.service.concurrencyService != nil {
		if batchLoad, loadErr := s.service.concurrencyService.GetAccountsLoadBatch(ctx, loadReq); loadErr == nil {
			loadMap = batchLoad
		} else {
			slog.Warn("openai_scheduler_load_batch_failed", "error", loadErr)
		}
	}

	plan := s.buildOpenAIAccountLoadPlan(req, filtered, loadMap)
	candidateCount := plan.candidateCount
	topK := plan.topK
	loadSkew := plan.loadSkew
	selectionOrder := plan.selectionOrder
	if req.RequireCompact && len(plan.candidates) == 0 && len(plan.staleSnapshotCompactRetry) == 0 {
		return nil, 0, 0, 0, ErrNoAvailableCompactAccounts
	}
	if req.RequireCompact && len(selectionOrder) == 0 && s.service.schedulerSnapshot == nil {
		return nil, candidateCount, topK, loadSkew, ErrNoAvailableCompactAccounts
	}
	if len(selectionOrder) == 0 {
		return nil, candidateCount, topK, loadSkew, noAvailableOpenAISelectionError(req.RequestedModel, req.RequireCompact && len(plan.allCandidates) > 0)
	}

	result, compactBlocked, acquireErr := s.tryAcquireOpenAISelectionOrder(ctx, req, selectionOrder)
	if acquireErr != nil {
		return nil, candidateCount, topK, loadSkew, acquireErr
	}
	if result != nil {
		return result, candidateCount, topK, loadSkew, nil
	}

	if s.service.concurrencyService != nil {
		if freshLoadMap, loadErr := s.service.concurrencyService.GetAccountsLoadBatchFresh(ctx, loadReq); loadErr == nil {
			freshPlan := s.buildOpenAIAccountLoadPlan(req, filtered, freshLoadMap)
			if len(freshPlan.selectionOrder) > 0 {
				freshResult, freshCompactBlocked, freshAcquireErr := s.tryAcquireOpenAISelectionOrder(ctx, req, freshPlan.selectionOrder)
				if freshAcquireErr != nil {
					return nil, candidateCount, topK, loadSkew, freshAcquireErr
				}
				if freshResult != nil {
					return freshResult, freshPlan.candidateCount, freshPlan.topK, freshPlan.loadSkew, nil
				}
				compactBlocked = compactBlocked || freshCompactBlocked
				selectionOrder = freshPlan.selectionOrder
				candidateCount = freshPlan.candidateCount
				topK = freshPlan.topK
				loadSkew = freshPlan.loadSkew
			}
		}
	}

	cfg := s.service.schedulingConfig()
	// WaitPlan.MaxConcurrency 使用 Concurrency（非 EffectiveLoadFactor），因为 WaitPlan 控制的是 Redis 实际并发槽位等待。
	for _, candidate := range selectionOrder {
		fresh := s.service.resolveFreshSchedulableOpenAIAccount(ctx, candidate.account, req.RequestedModel, false)
		if fresh == nil || !s.service.openAIAccountMatchesCurrentGroup(ctx, fresh, req.GroupID) || !s.isAccountTransportCompatible(fresh, req.RequiredTransport) || !s.isAccountRequestCompatible(ctx, fresh, req) {
			continue
		}
		if s.costPreferenceEnabled(req) {
			var freshErr error
			fresh, freshErr = s.service.freshOpenAIPreferenceCandidate(ctx, req, fresh.ID)
			if freshErr != nil {
				return nil, candidateCount, topK, loadSkew, fmt.Errorf("recheck OpenAI selection: %w", freshErr)
			}
		} else {
			var recheckErr error
			fresh, recheckErr = s.service.recheckSelectedOpenAIAccountFromDBWithError(ctx, fresh, req.RequestedModel, false)
			if recheckErr != nil {
				return nil, candidateCount, topK, loadSkew, fmt.Errorf("recheck OpenAI selection: %w", recheckErr)
			}
		}
		if fresh == nil || !s.service.openAIAccountMatchesCurrentGroup(ctx, fresh, req.GroupID) || !s.isAccountTransportCompatible(fresh, req.RequiredTransport) || !s.isAccountRequestCompatible(ctx, fresh, req) {
			continue
		}
		if req.RequireCompact && openAICompactSupportTier(fresh) == 0 {
			compactBlocked = true
			continue
		}
		return &AccountSelectionResult{
			Account: fresh,
			WaitPlan: &AccountWaitPlan{
				AccountID:      fresh.ID,
				MaxConcurrency: fresh.Concurrency,
				Timeout:        cfg.FallbackWaitTimeout,
				MaxWaiting:     cfg.FallbackMaxWaiting,
			},
		}, candidateCount, topK, loadSkew, nil
	}

	slog.Warn("openai_scheduler_no_available_accounts", "pool", len(accounts), "filtered", exclusions, "selection_order_exhausted", true, "group_id", derefGroupID(req.GroupID), "model", req.RequestedModel)
	return nil, candidateCount, topK, loadSkew, noAvailableOpenAISelectionError(req.RequestedModel, compactBlocked)
}

func (s *defaultOpenAIAccountScheduler) isAccountTransportCompatible(account *Account, requiredTransport OpenAIUpstreamTransport) bool {
	if requiredTransport == OpenAIUpstreamTransportAny || requiredTransport == OpenAIUpstreamTransportHTTPSSE {
		return true
	}
	if s == nil || s.service == nil {
		return false
	}
	return s.service.isOpenAIAccountTransportCompatible(account, requiredTransport)
}

func (s *defaultOpenAIAccountScheduler) isAccountRequestCompatible(ctx context.Context, account *Account, req OpenAIAccountScheduleRequest) bool {
	compatible, _ := s.isAccountRequestCompatibleReason(ctx, account, req)
	return compatible
}
func (s *defaultOpenAIAccountScheduler) isAccountRequestCompatibleReason(ctx context.Context, account *Account, req OpenAIAccountScheduleRequest) (bool, string) {
	if account == nil {
		return false, "not_schedulable"
	}
	if source, ok := CompositeRouteSourceFromContext(ctx); ok && source == CompositeRouteSourceAccount {
		if publicModel, modelOK := RequestedPublicModelFromContext(ctx); modelOK && !explicitModelMappingClaims(*account, publicModel) {
			return false, "account_model_not_owned"
		}
	}
	if !profitControlAdmitsAccount(ctx, account, profitGateFromContext(ctx)) {
		return false, profitControlRejectThreshold
	}
	if s != nil && s.service != nil && !s.service.alphaSearchSelectionAllows(ctx, account) {
		return false, "capability_mismatch"
	}
	requirePrivacy := req.RequirePrivacySet
	if !requirePrivacy && s != nil && s.service != nil && req.GroupID != nil {
		requirePrivacy = s.service.openAIGroupRequiresPrivacySet(ctx, req.GroupID)
	}
	if requirePrivacy && !account.IsPrivacySet() {
		return false, "privacy_not_set"
	}
	if !s.service.openAISimplePlatformPool(ctx, req.GroupID) && ((req.GroupID != nil && len(account.AccountGroups)+len(account.GroupIDs)+len(account.Groups) > 0 && !openAIStickyAccountMatchesGroup(account, req.GroupID)) || (req.GroupID == nil && !openAIStickyAccountMatchesGroup(account, nil))) {
		return false, "group_mismatch"
	}
	if s != nil && s.service != nil && s.service.rateLimitService != nil && s.service.rateLimitService.ApplyAccountSchedulingThreshold(ctx, account) {
		return false, "quota_threshold"
	}
	if s != nil && s.service != nil && s.service.isOpenAIAccountRequestRuntimeBlocked(account, req.RequestedModel) {
		return false, "runtime_blocked"
	}
	// Quota auto-pause must run before TopK truncation so paused accounts cannot
	// crowd healthy candidates out of TopK and trigger false "no available accounts".
	if paused, reason := shouldAutoPauseOpenAIAccountByQuota(ctx, account); paused {
		logOpenAIAccountAutoPausedByQuota(ctx, account, reason)
		if reason.reason != "" {
			return false, reason.reason
		}
		return false, "quota_auto_paused"
	}
	// 代理断流熔断：第一轮排除被隔离代理下的账号；fail-open 重选时 ctx 带旁路标记（V02-T06）。
	if s != nil && s.service != nil && s.service.isOpenAIProxyStreamQuarantined(ctx, account) {
		return false, "proxy_stream_quarantined"
	}
	if req.RequestedModel != "" && !supportsOpenAIRequestModel(account, req.RequestedModel, req.RequireCompact) {
		return false, "model_not_supported"
	}
	if openAIRequestModelRateLimitedWithContext(ctx, account, req.RequestedModel, req.RequireCompact) {
		return false, "model_rate_limited"
	}
	if req.GroupID != nil && s != nil && s.service != nil && s.service.needsUpstreamChannelRestrictionCheck(ctx, req.GroupID) && s.service.isUpstreamModelRestrictedByChannel(ctx, *req.GroupID, account, req.RequestedModel, req.RequireCompact) {
		return false, "channel_upstream_restricted"
	}
	if !account.SupportsOpenAIEndpointCapability(req.RequiredCapability) || !account.SupportsOpenAIImageRequest(req.RequiredImageCapability, req.RequestedModel) {
		return false, "capability_mismatch"
	}
	if vetoed, reason := openAIImageSizeVetoReason(ctx, account); vetoed {
		return false, reason
	}
	return true, ""
}

func (s *defaultOpenAIAccountScheduler) ReportResult(accountID int64, success bool, firstTokenMs *int) {
	if s == nil || s.stats == nil {
		return
	}
	s.stats.report(accountID, success, firstTokenMs)
}

func (s *defaultOpenAIAccountScheduler) ReportSwitch() {
	if s == nil {
		return
	}
	s.metrics.recordSwitch()
}

func (s *defaultOpenAIAccountScheduler) SnapshotMetrics() OpenAIAccountSchedulerMetricsSnapshot {
	if s == nil {
		return OpenAIAccountSchedulerMetricsSnapshot{}
	}

	selectTotal := s.metrics.selectTotal.Load()
	prevHit := s.metrics.stickyPreviousHitTotal.Load()
	sessionHit := s.metrics.stickySessionHitTotal.Load()
	stickyHit := s.metrics.stickyHitTotal.Load()
	switchTotal := s.metrics.accountSwitchTotal.Load()
	latencyTotal := s.metrics.latencyMsTotal.Load()
	loadSkewTotal := s.metrics.loadSkewMilliTotal.Load()

	snapshot := OpenAIAccountSchedulerMetricsSnapshot{
		SelectTotal:              selectTotal,
		StickyPreviousHitTotal:   prevHit,
		StickySessionHitTotal:    sessionHit,
		LoadBalanceSelectTotal:   s.metrics.loadBalanceSelectTotal.Load(),
		AccountSwitchTotal:       switchTotal,
		SchedulerLatencyMsTotal:  latencyTotal,
		RuntimeStatsAccountCount: s.stats.size(),
	}
	if selectTotal > 0 {
		snapshot.SchedulerLatencyMsAvg = float64(latencyTotal) / float64(selectTotal)
		snapshot.StickyHitRatio = float64(stickyHit) / float64(selectTotal)
		snapshot.AccountSwitchRate = float64(switchTotal) / float64(selectTotal)
		snapshot.LoadSkewAvg = float64(loadSkewTotal) / 1000 / float64(selectTotal)
	}
	return snapshot
}

func (s *OpenAIGatewayService) openAIAdvancedSchedulerSettingRepo() SettingRepository {
	if s == nil || s.rateLimitService == nil || s.rateLimitService.settingService == nil {
		return nil
	}
	return s.rateLimitService.settingService.settingRepo
}

func (s *OpenAIGatewayService) isOpenAIAdvancedSchedulerEnabled(ctx context.Context) bool {
	if cached, ok := openAIAdvancedSchedulerSettingCache.Load().(*cachedOpenAIAdvancedSchedulerSetting); ok && cached != nil {
		if time.Now().UnixNano() < cached.expiresAt {
			return cached.enabled
		}
	}

	result, _, _ := openAIAdvancedSchedulerSettingSF.Do(openAIAdvancedSchedulerSettingKey, func() (any, error) {
		if cached, ok := openAIAdvancedSchedulerSettingCache.Load().(*cachedOpenAIAdvancedSchedulerSetting); ok && cached != nil {
			if time.Now().UnixNano() < cached.expiresAt {
				return cached.enabled, nil
			}
		}

		prior, _ := openAIAdvancedSchedulerSettingCache.Load().(*cachedOpenAIAdvancedSchedulerSetting)
		enabled := false
		ttl := openAIAdvancedSchedulerSettingCacheTTL
		if repo := s.openAIAdvancedSchedulerSettingRepo(); repo != nil {
			dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), openAIAdvancedSchedulerSettingDBTimeout)
			defer cancel()

			value, err := repo.GetValue(dbCtx, openAIAdvancedSchedulerSettingKey)
			if err == nil {
				enabled = strings.EqualFold(strings.TrimSpace(value), "true")
			} else if !errors.Is(err, ErrSettingNotFound) {
				if prior != nil {
					enabled = prior.enabled
				}
				ttl = time.Second
			}
		}

		openAIAdvancedSchedulerSettingCache.Store(&cachedOpenAIAdvancedSchedulerSetting{
			enabled:   enabled,
			expiresAt: time.Now().Add(ttl).UnixNano(),
		})
		return enabled, nil
	})

	enabled, _ := result.(bool)
	return enabled
}

func (s *OpenAIGatewayService) getOpenAIAccountScheduler(ctx context.Context) OpenAIAccountScheduler {
	if s == nil {
		return nil
	}
	if !s.isOpenAIAdvancedSchedulerEnabled(ctx) {
		return nil
	}
	s.openaiSchedulerOnce.Do(func() {
		if s.openaiAccountStats == nil {
			s.openaiAccountStats = newOpenAIAccountRuntimeStats()
		}
		if s.openaiScheduler == nil {
			s.openaiScheduler = newDefaultOpenAIAccountScheduler(s, s.openaiAccountStats)
		}
	})
	return s.openaiScheduler
}

func resetOpenAIAdvancedSchedulerSettingCacheForTest() {
	openAIAdvancedSchedulerSettingCache = atomic.Value{}
	openAIAdvancedSchedulerSettingSF = singleflight.Group{}
}

func (s *OpenAIGatewayService) SelectAccountWithScheduler(
	ctx context.Context,
	groupID *int64,
	previousResponseID string,
	sessionHash string,
	requestedModel string,
	excludedIDs map[int64]struct{},
	requiredTransport OpenAIUpstreamTransport,
	requireCompact bool,
) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error) {
	if _, pinned := compositePlatformForGroup(ctx, groupID); pinned {
		return nil, OpenAIAccountScheduleDecision{}, fmt.Errorf("composite request requires provider-aware account selection")
	}
	return s.selectAccountWithScheduler(ctx, OpenAIAccountScheduleRequest{GroupID: groupID, PreviousResponseID: previousResponseID, SessionHash: sessionHash, RequestedModel: requestedModel, ExcludedIDs: excludedIDs, RequiredTransport: requiredTransport, RequireCompact: requireCompact, UseUpstreamTokenCost: true})
}

func (s *OpenAIGatewayService) SelectAccountWithSchedulerForImages(
	ctx context.Context,
	groupID *int64,
	sessionHash string,
	requestedModel string,
	excludedIDs map[int64]struct{},
	requiredCapability OpenAIImagesCapability,
) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error) {
	if target, pinned := compositePlatformForGroup(ctx, groupID); pinned {
		if target != PlatformOpenAI {
			return nil, OpenAIAccountScheduleDecision{Layer: openAIAccountScheduleLayerLoadBalance}, ErrNoAvailableAccounts
		}
	}
	req := OpenAIAccountScheduleRequest{GroupID: groupID, SessionHash: sessionHash, RequestedModel: requestedModel, ExcludedIDs: excludedIDs, RequiredTransport: OpenAIUpstreamTransportHTTPSSE, RequiredImageCapability: requiredCapability}
	selection, decision, err := s.selectAccountWithScheduler(ctx, req)
	if err == nil && selection != nil && selection.Account != nil {
		return selection, decision, nil
	}
	// 如果要求 native 能力（如指定了模型）但没有可用的 APIKey 账号，回退到 basic（OAuth 账号）
	if requiredCapability == OpenAIImagesCapabilityNative {
		req.RequiredImageCapability = OpenAIImagesCapabilityBasic
		return s.selectAccountWithScheduler(ctx, req)
	}
	return selection, decision, err
}

// SelectAccountWithSchedulerForCapability selects an account for an
// OpenAI-compatible platform while enforcing the endpoint capability.
func (s *OpenAIGatewayService) SelectAccountWithSchedulerForCapability(
	ctx context.Context,
	groupID *int64,
	previousResponseID string,
	sessionHash string,
	requestedModel string,
	excludedIDs map[int64]struct{},
	requiredTransport OpenAIUpstreamTransport,
	requiredCapability OpenAIEndpointCapability,
	requireCompact bool,
	previousResponseCanMove bool,
	useUpstreamTokenCost bool,
	platformOverride ...string,
) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error) {
	platform := PlatformOpenAI
	if len(platformOverride) > 0 && platformOverride[0] != "" {
		platform = platformOverride[0]
	}
	if target, ok := compositePlatformForGroup(ctx, groupID); ok {
		platform = target
	}
	if platform == PlatformOpenAI {
		return s.selectAccountWithScheduler(ctx, OpenAIAccountScheduleRequest{
			GroupID: groupID, PreviousResponseID: previousResponseID, SessionHash: sessionHash,
			RequestedModel: requestedModel, ExcludedIDs: excludedIDs, RequiredTransport: requiredTransport,
			RequiredCapability: requiredCapability, RequireCompact: requireCompact,
			PreviousResponseCanMove: previousResponseCanMove, UseUpstreamTokenCost: useUpstreamTokenCost,
		})
	}
	return s.selectCompatiblePlatformAccount(ctx, groupID, sessionHash, requestedModel, excludedIDs, requiredCapability, platform)
}

// SelectAccountForTokenCount selects an account for a non-billable token-count
// request without acquiring or waiting for a generation concurrency slot.
func (s *OpenAIGatewayService) SelectAccountForTokenCount(
	ctx context.Context,
	groupID *int64,
	sessionHash string,
	requestedModel string,
	requiredCapability OpenAIEndpointCapability,
	platform string,
) (*Account, error) {
	ctx = WithProfitControlSuppressed(ctx)
	ctx = s.withOpenAIQuotaAutoPauseContext(ctx)
	normalizedPlatform := strings.TrimSpace(platform)
	if normalizedPlatform == "" {
		normalizedPlatform = PlatformOpenAI
	}
	if target, ok := compositePlatformForGroup(ctx, groupID); ok {
		normalizedPlatform = target
	}
	if normalizedPlatform == PlatformOpenAI {
		return s.selectAccountForModelWithExclusions(ctx, OpenAIAccountScheduleRequest{
			GroupID:            groupID,
			SessionHash:        sessionHash,
			RequestedModel:     requestedModel,
			RequiredCapability: requiredCapability,
		}, nil)
	}
	candidates, _, err := s.listEligibleCompatiblePlatformCandidates(
		ctx, groupID, sessionHash, requestedModel, nil, requiredCapability, normalizedPlatform,
	)
	if err != nil {
		return nil, err
	}
	if len(candidates) == 0 {
		return nil, ErrNoAvailableAccounts
	}
	return candidates[0], nil
}

// ReportOpenAIAccountScheduleModelResult preserves the local scheduler API and
// clears model-scoped transient failures after a successful call.
func (s *OpenAIGatewayService) ReportOpenAIAccountScheduleModelResult(accountID int64, model string, success bool, firstTokenMs *int) {
	if success && s != nil {
		s.clearOpenAIAccountModelTransientState(accountID, normalizeOpenAIAccountModelTransientModel(model))
	}
	s.ReportOpenAIAccountScheduleResult(accountID, success, firstTokenMs)
}

// ReportOpenAIAccountScheduleResultWithModel reports one scheduling attempt
// outcome along with the canonical model key so model-scoped transient failure
// streaks are cleared on success.
func (s *OpenAIGatewayService) ReportOpenAIAccountScheduleResultWithModel(accountID int64, model string, success bool, firstTokenMs *int) {
	s.ReportOpenAIAccountScheduleModelResult(accountID, model, success, firstTokenMs)
}

// ReportOpenAIAccountScheduleResultForAccountWithModel is the model-aware
// counterpart of ReportOpenAIAccountScheduleResultForAccount.
//
// Single canonicalization boundary (V12-R107): requestedModel MUST be the
// unmapped routing/requested model; this method maps it once via
// canonicalOpenAIAccountSchedulingModel and clears ONLY that exact scheduling
// key (preventing A -> B -> C double-canonicalization).
func (s *OpenAIGatewayService) ReportOpenAIAccountScheduleResultForAccountWithModel(account *Account, requestedModel string, success bool, firstTokenMs *int, observedErr ...error) bool {
	if account == nil {
		return false
	}
	if success && s != nil {
		canonicalModel := canonicalOpenAIAccountSchedulingModel(account, requestedModel)
		if normalized := normalizeOpenAIAccountModelTransientModel(canonicalModel); normalized != "" {
			s.clearOpenAIAccountModelTransientState(account.ID, normalized)
		}
	}
	return s.ReportOpenAIAccountScheduleResultForAccount(account, success, firstTokenMs, observedErr...)
}

// selectAccountWithScheduler 包一层代理断流熔断的 fail-open（上游 da49ce3f2，V02-T06）：
// 所有候选都在被隔离代理下导致无可用账号时，带旁路标记整轮重选一次，隔离退化为偏好。
// CCAI 在调用前已经把非 OpenAI 平台分流出去（SelectAccountWithSchedulerForCapability），
// 不需要上游的平台判断。
type openAIGroupPrivacyRequirementContextKey struct{}

type openAIGroupPrivacyRequirement struct {
	groupID  int64
	required bool
}

func (s *OpenAIGatewayService) withOpenAIGroupPrivacyRequirement(ctx context.Context, groupID *int64) context.Context {
	return context.WithValue(ctx, openAIGroupPrivacyRequirementContextKey{}, openAIGroupPrivacyRequirement{
		groupID:  derefGroupID(groupID),
		required: s.loadOpenAIGroupRequiresPrivacySet(ctx, groupID),
	})
}

func (s *OpenAIGatewayService) openAIGroupRequiresPrivacySet(ctx context.Context, groupID *int64) bool {
	if cached, ok := ctx.Value(openAIGroupPrivacyRequirementContextKey{}).(openAIGroupPrivacyRequirement); ok && cached.groupID == derefGroupID(groupID) {
		return cached.required
	}
	return s.loadOpenAIGroupRequiresPrivacySet(ctx, groupID)
}

func (s *OpenAIGatewayService) loadOpenAIGroupRequiresPrivacySet(ctx context.Context, groupID *int64) bool {
	if s == nil || groupID == nil {
		return false
	}
	// 直连请求的被调度分组即认证分组，复用 auth 快照；composite 等 ID 不一致时回源。
	if ctxGroup, ok := ctx.Value(ctxkey.Group).(*Group); ok && IsGroupContextValid(ctxGroup) && ctxGroup.ID == *groupID {
		return ctxGroup.RequirePrivacySet
	}
	if s.schedulerSnapshot == nil || s.schedulerSnapshot.groupRepo == nil {
		return false
	}
	// GetByID 会聚合账号计数；隐私开关只在分组行上。
	group, err := s.schedulerSnapshot.groupRepo.GetByIDLite(ctx, *groupID)
	if err != nil {
		return true
	}
	return group != nil && group.RequirePrivacySet
}

func (s *OpenAIGatewayService) selectAccountWithScheduler(ctx context.Context, req OpenAIAccountScheduleRequest) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error) {
	ctx = withOpenAISelectionBudget(ctx)
	ctx = s.withOpenAIQuotaAutoPauseContext(ctx)
	ctx = s.withOpenAIGroupPrivacyRequirement(ctx, req.GroupID)
	if req.RequiredImageCapability == "" {
		ctx = s.withOpenAIProfitGate(ctx, req.GroupID)
	}
	req.UseUpstreamTokenCost = req.UseUpstreamTokenCost && req.RequiredImageCapability == "" && req.RequestedModel != "" && !profitControlSuppressed(ctx)
	selectOnce := func(passCtx context.Context) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error) {
		selection, decision, err := s.selectAccountWithSchedulerOnce(passCtx, req)
		if failure := openAISelectionFailure(passCtx); failure != nil {
			if selection != nil && selection.ReleaseFunc != nil {
				selection.ReleaseFunc()
			}
			return nil, decision, failure
		}
		return selection, decision, err
	}
	// Only bypass proxy quarantine after exhausting all image-size tiers.
	selection, decision, err := selectOpenAIAccountByImageSizePasses(ctx, selectOnce)
	if s.shouldRetryOpenAISelectionWithQuarantineBypass(ctx, err, req.RequestedModel) {
		return selectOpenAIAccountByImageSizePasses(withOpenAIProxyStreamQuarantineBypass(ctx), selectOnce)
	}
	return selection, decision, err
}

func (s *OpenAIGatewayService) selectAccountWithSchedulerOnce(ctx context.Context, req OpenAIAccountScheduleRequest) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error) {
	decision := OpenAIAccountScheduleDecision{}
	preserveGuardianParentBinding := preserveOpenAIGuardianParentBinding(ctx, req.SessionHash)
	req.PreserveStickyBinding = req.PreserveStickyBinding || preserveGuardianParentBinding || s.openAIImageSizeSpilloverKeepsStickyBinding(ctx, req.GroupID, req.SessionHash)
	req.RequirePrivacySet = s.openAIGroupRequiresPrivacySet(ctx, req.GroupID)
	if strings.TrimSpace(req.PreviousResponseID) == "" {
		req.GuardianParentAccountID = s.resolveOpenAIGuardianParentAccountID(ctx, req.GroupID)
	}
	scheduler := s.getOpenAIAccountScheduler(ctx)
	if scheduler == nil {
		if req.UseUpstreamTokenCost {
			req.Controls = s.schedulerControls(ctx)
		}
		decision.Layer = openAIAccountScheduleLayerLoadBalance
		if req.GuardianParentAccountID > 0 {
			if s.checkChannelPricingRestriction(ctx, req.GroupID, req.RequestedModel) {
				slog.Warn("channel pricing restriction blocked request", "group_id", derefGroupID(req.GroupID), "model", req.RequestedModel)
				return nil, decision, fmt.Errorf("%w supporting model: %s (channel pricing restriction)", ErrNoAvailableAccounts, req.RequestedModel)
			}
			parentReq := req
			parentReq.StickyAccountID = req.GuardianParentAccountID
			parentReq.PreserveStickyBinding = true
			fallbackScheduler := &defaultOpenAIAccountScheduler{service: s, stats: newOpenAIAccountRuntimeStats()}
			selection, _, err := fallbackScheduler.selectBySessionHash(ctx, parentReq)
			if err != nil {
				return nil, decision, err
			}
			if selection != nil && selection.Account != nil {
				decision.Layer = openAIAccountScheduleLayerGuardianParent
				decision.StickySessionHit = true
				decision.SelectedAccountID = selection.Account.ID
				decision.SelectedAccountType = selection.Account.Type
				return selection, decision, nil
			}
		}
		if req.PreserveStickyBinding {
			req.SessionHash = ""
		}
		if selection, hit, err := s.selectLegacyAccountByPreviousResponse(ctx, req); err != nil {
			return nil, decision, err
		} else if hit {
			decision.Layer = openAIAccountScheduleLayerPreviousResponse
			decision.StickyPreviousHit = true
			decision.SelectedAccountID = selection.Account.ID
			decision.SelectedAccountType = selection.Account.Type
			return selection, decision, nil
		}
		selection, err := s.selectLegacyWithRecheck(ctx, req)
		applyLegacySelectionDecision(&decision, selection)
		return selection, decision, err
	}
	if s.checkChannelPricingRestriction(ctx, req.GroupID, req.RequestedModel) {
		slog.Warn("channel pricing restriction blocked request", "group_id", derefGroupID(req.GroupID), "model", req.RequestedModel)
		return nil, decision, fmt.Errorf("%w supporting model: %s (channel pricing restriction)", ErrNoAvailableAccounts, req.RequestedModel)
	}
	if req.SessionHash != "" && s.cache != nil {
		if id, err := s.getStickySessionAccountID(ctx, req.GroupID, req.SessionHash); err == nil && id > 0 {
			req.StickyAccountID = id
		}
	}
	return scheduler.Select(ctx, req)
}

func (s *OpenAIGatewayService) selectLegacyWithRecheck(ctx context.Context, req OpenAIAccountScheduleRequest) (*AccountSelectionResult, error) {
	req.ExcludedIDs = cloneExcludedAccountIDs(req.ExcludedIDs)
	for {
		selection, err := s.selectAccountWithLoadAwareness(ctx, req)
		if err != nil || selection == nil || selection.Account == nil {
			return selection, err
		}
		id := selection.Account.ID
		if req.Controls.LowUpstreamRatePriorityEnabled {
			if selection.Acquired {
				return selection, nil
			}
			selection, err = s.confirmOpenAISelection(ctx, req, selection)
			if err != nil || selection != nil {
				return selection, err
			}
		} else {
			a := selection.Account
			if a.SupportsOpenAIImageRequest(req.RequiredImageCapability, req.RequestedModel) && a.SupportsOpenAIEndpointCapability(req.RequiredCapability) && s.isOpenAIAccountTransportCompatible(a, req.RequiredTransport) && profitControlAdmitsAccount(ctx, a, profitGateFromContext(ctx)) {
				return selection, nil
			}
			if selection.ReleaseFunc != nil {
				selection.ReleaseFunc()
			}
		}
		if req.ExcludedIDs == nil {
			req.ExcludedIDs = make(map[int64]struct{})
		}
		if _, exists := req.ExcludedIDs[id]; exists {
			return nil, ErrNoAvailableAccounts
		}
		req.ExcludedIDs[id] = struct{}{}
	}
}

func cloneExcludedAccountIDs(excludedIDs map[int64]struct{}) map[int64]struct{} {
	if len(excludedIDs) == 0 {
		return nil
	}
	cloned := make(map[int64]struct{}, len(excludedIDs))
	for id := range excludedIDs {
		cloned[id] = struct{}{}
	}
	return cloned
}

func (s *OpenAIGatewayService) isOpenAIAccountTransportCompatible(account *Account, requiredTransport OpenAIUpstreamTransport) bool {
	if requiredTransport == OpenAIUpstreamTransportAny || requiredTransport == OpenAIUpstreamTransportHTTPSSE {
		return true
	}
	if s == nil || account == nil {
		return false
	}
	return s.getOpenAIWSProtocolResolver().Resolve(account).Transport == requiredTransport
}

// ShouldSkipOpenAISchedulerFailureReport reports whether an attempt failure is
// deterministic to the caller's request (such as exceeding the model's context
// window or non-retryable client 4xx rejections) or reflects ingress control
// cancellation (lease loss / preemption), and therefore must not penalize
// OpenAI account scheduler health.
func ShouldSkipOpenAISchedulerFailureReport(err error) bool {
	if err == nil {
		return false
	}
	if IsOpenAIContextWindowRejection(err) ||
		errors.Is(err, ErrOpenAIWSIngressLeaseLost) ||
		IsOpenAIWSSessionPreemptedError(err) {
		return true
	}
	var imageUpstreamErr *OpenAIImagesUpstreamError
	if errors.As(err, &imageUpstreamErr) && imageUpstreamErr != nil && !IsOpenAIImagesRetryableUpstreamError(imageUpstreamErr) {
		return true
	}
	return false
}

func (s *OpenAIGatewayService) ReportOpenAIAccountScheduleResult(accountID int64, success bool, firstTokenMs *int) {
	if success {
		s.openaiOAuth429RetryStartedAt.Delete(accountID)
	}
	scheduler := s.getOpenAIAccountScheduler(context.Background())
	if scheduler == nil {
		return
	}
	scheduler.ReportResult(accountID, success, firstTokenMs)
}

// ReportOpenAIAccountScheduleResultForAccount reports one attempt outcome for an
// account. Pass the classified UpstreamFailoverError on failover failures so the
// API-key health breaker can count it. Failures count toward the rolling window;
// successes clear it. The breaker only touches Redis when it is enabled and the
// account is an eligible pool API-key account. Each attempt must call this once.
func (s *OpenAIGatewayService) ReportOpenAIAccountScheduleResultForAccount(account *Account, success bool, firstTokenMs *int, observedErr ...error) bool {
	if account == nil {
		return false
	}
	if !success && len(observedErr) > 0 && ShouldSkipOpenAISchedulerFailureReport(observedErr[0]) {
		return false
	}
	healthTripped := false
	if s != nil && s.rateLimitService != nil {
		if success {
			s.rateLimitService.ObserveOpenAIAPIKeyHealthSuccess(context.Background(), account)
		} else if len(observedErr) > 0 && observedErr[0] != nil {
			healthTripped = s.rateLimitService.ObserveOpenAIAPIKeyHealthFailure(context.Background(), account, observedErr[0])
		}
	}
	s.ReportOpenAIAccountScheduleResult(account.ID, success, firstTokenMs)
	return healthTripped
}

func (s *OpenAIGatewayService) RecordOpenAIAccountSwitch() {
	scheduler := s.getOpenAIAccountScheduler(context.Background())
	if scheduler == nil {
		return
	}
	scheduler.ReportSwitch()
}

func (s *OpenAIGatewayService) SnapshotOpenAIAccountSchedulerMetrics() OpenAIAccountSchedulerMetricsSnapshot {
	scheduler := s.getOpenAIAccountScheduler(context.Background())
	if scheduler == nil {
		return OpenAIAccountSchedulerMetricsSnapshot{}
	}
	return scheduler.SnapshotMetrics()
}

func (s *OpenAIGatewayService) openAIWSSessionStickyTTL() time.Duration {
	if s != nil && s.cfg != nil && s.cfg.Gateway.OpenAIWS.StickySessionTTLSeconds > 0 {
		return time.Duration(s.cfg.Gateway.OpenAIWS.StickySessionTTLSeconds) * time.Second
	}
	return openaiStickySessionTTL
}

func (s *OpenAIGatewayService) openAIWSLBTopK() int {
	if s != nil && s.cfg != nil && s.cfg.Gateway.OpenAIWS.LBTopK > 0 {
		return s.cfg.Gateway.OpenAIWS.LBTopK
	}
	return 7
}

func (s *OpenAIGatewayService) openAIStickyEscapeConfig() openAIStickyEscapeConfig {
	if s != nil && s.cfg != nil {
		cfg := s.cfg.Gateway.OpenAIScheduler
		// 全零且未显式启用的 Config 保持关闭（enabled 不再被零值兜底改写）。
		enabled := cfg.StickyEscapeEnabled
		ttftMs := float64(cfg.StickyEscapeTTFTMs)
		if ttftMs <= 0 {
			ttftMs = 15000
		}
		errorRate := cfg.StickyEscapeErrorRate
		if errorRate < 0 || errorRate > 1 {
			errorRate = 0.5
		}
		// 仅当显式 enabled=true 且两个阈值都缺省（零值）时补默认阈值。
		// load() 路径下 ttft 已由 setDefaults 保证非零，因此 error_rate 显式 0 仍保持为 0（任何错误即逃逸）。
		if enabled && errorRate == 0 && cfg.StickyEscapeTTFTMs == 0 {
			errorRate = 0.5
		}
		return openAIStickyEscapeConfig{
			enabled:   enabled,
			ttftMs:    ttftMs,
			errorRate: errorRate,
		}
	}
	return openAIStickyEscapeConfig{
		enabled:   true,
		ttftMs:    15000,
		errorRate: 0.5,
	}
}

func (s *OpenAIGatewayService) openAIWSSchedulerWeights() GatewayOpenAIWSSchedulerScoreWeightsView {
	if s != nil && s.cfg != nil {
		return GatewayOpenAIWSSchedulerScoreWeightsView{
			Priority:      s.cfg.Gateway.OpenAIWS.SchedulerScoreWeights.Priority,
			Load:          s.cfg.Gateway.OpenAIWS.SchedulerScoreWeights.Load,
			Queue:         s.cfg.Gateway.OpenAIWS.SchedulerScoreWeights.Queue,
			ErrorRate:     s.cfg.Gateway.OpenAIWS.SchedulerScoreWeights.ErrorRate,
			TTFT:          s.cfg.Gateway.OpenAIWS.SchedulerScoreWeights.TTFT,
			Reset:         s.cfg.Gateway.OpenAIWS.SchedulerScoreWeights.Reset,
			QuotaHeadroom: s.cfg.Gateway.OpenAIWS.SchedulerScoreWeights.QuotaHeadroom,
			UpstreamCost:  s.cfg.Gateway.OpenAIWS.SchedulerScoreWeights.UpstreamCost,
		}
	}
	return GatewayOpenAIWSSchedulerScoreWeightsView{
		Priority:  1.0,
		Load:      1.0,
		Queue:     0.7,
		ErrorRate: 0.8,
		TTFT:      0.5,
	}
}

type GatewayOpenAIWSSchedulerScoreWeightsView struct {
	Priority      float64
	Load          float64
	Queue         float64
	ErrorRate     float64
	TTFT          float64
	Reset         float64
	QuotaHeadroom float64
	UpstreamCost  float64
}

func clamp01(value float64) float64 {
	switch {
	case value < 0:
		return 0
	case value > 1:
		return 1
	default:
		return value
	}
}

func calcLoadSkewByMoments(sum float64, sumSquares float64, count int) float64 {
	if count <= 1 {
		return 0
	}
	mean := sum / float64(count)
	variance := sumSquares/float64(count) - mean*mean
	if variance < 0 {
		variance = 0
	}
	return math.Sqrt(variance)
}
