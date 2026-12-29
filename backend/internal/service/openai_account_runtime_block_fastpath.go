package service

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	openAIAccountStateUpdateTimeout = 5 * time.Second
	openAIOAuth429FallbackCooldown  = 5 * time.Second
	// Same-account retry window for non-shadow OpenAI OAuth/SetupToken 429s. The
	// gateway keeps trying the same account for at most this window, with a
	// bounded per-attempt delay, before switching accounts.
	openAIOAuth429RetryWindow             = 2 * time.Minute
	openAIOAuth429RetryDelay              = 500 * time.Millisecond
	openAIOAuth429MaxRetryDelay           = 8 * time.Second
	openAIOAuth429MaxAccountAttempts      = 3
	openAIStopSchedulingBridgeCooldown    = 2 * time.Minute
	openAIOAuth429StormWindow             = 10 * time.Second
	openAIOAuth429StormThreshold          = 20
	openAIOAuth429StormMaxAccountSwitches = 1
	openAITeamRuntimeBlockRecheckInterval = 30 * time.Second
)

func openAIAccountStateContext(ctx context.Context) (context.Context, context.CancelFunc) {
	base := context.Background()
	if ctx != nil {
		base = context.WithoutCancel(ctx)
	}
	return context.WithTimeout(base, openAIAccountStateUpdateTimeout)
}

func isOpenAIOAuthAccount(account *Account) bool {
	return account != nil && account.IsOpenAIOAuthLike()
}

// OpenAIOAuth429FailoverState gives a Grok OAuth 429 exactly one follow-up
// account attempt, even when the next selected account uses API-key auth.
type OpenAIOAuth429FailoverState struct {
	grokOAuth429FollowupPending bool
}

type openAIOAuth429Disposition uint8

const (
	openAIOAuth429Transient openAIOAuth429Disposition = iota
	openAIOAuth429Quota5h
	openAIOAuth429Quota7d
	openAIOAuth429QuotaReset
)

// classifyOpenAIOAuth429 distinguishes genuine quota exhaustion from transient
// 429 throttling. Only an exhausted 5h/7d window (>=100%) or an explicit body
// reset timestamp counts as quota exhaustion.
func classifyOpenAIOAuth429(headers http.Header, responseBody []byte) (openAIOAuth429Disposition, *time.Time) {
	if snapshot := ParseCodexRateLimitHeaders(headers); snapshot != nil {
		if normalized := snapshot.Normalize(); normalized != nil {
			if normalized.Used7dPercent != nil && *normalized.Used7dPercent >= 100 {
				if normalized.Reset7dSeconds != nil {
					resetAt := time.Now().Add(time.Duration(*normalized.Reset7dSeconds) * time.Second)
					return openAIOAuth429Quota7d, &resetAt
				}
				return openAIOAuth429Quota7d, nil
			}
			if normalized.Used5hPercent != nil && *normalized.Used5hPercent >= 100 {
				if normalized.Reset5hSeconds != nil {
					resetAt := time.Now().Add(time.Duration(*normalized.Reset5hSeconds) * time.Second)
					return openAIOAuth429Quota5h, &resetAt
				}
				return openAIOAuth429Quota5h, nil
			}
		}
	}
	if resetAt := calculateOpenAI429ResetTime(headers); resetAt != nil {
		return openAIOAuth429QuotaReset, resetAt
	}
	if resetUnix := parseOpenAIRateLimitResetTime(responseBody); resetUnix != nil {
		resetAt := time.Unix(*resetUnix, 0)
		return openAIOAuth429QuotaReset, &resetAt
	}
	return openAIOAuth429Transient, nil
}

// GrokOAuth429FollowupPending reports that the request is on its last eligible account.
func (s *OpenAIOAuth429FailoverState) GrokOAuth429FollowupPending() bool {
	return s != nil && s.grokOAuth429FollowupPending
}

func isOpenAIAccount(account *Account) bool {
	return account != nil && (account.Platform == PlatformOpenAI || account.Platform == PlatformGrok)
}

func isGrokOAuthAccount(account *Account) bool {
	return account != nil && account.Platform == PlatformGrok && account.Type == AccountTypeOAuth
}

func (s *OpenAIGatewayService) applyOpenAITeamRuntimeBlock(stateCtx context.Context, account *Account, statusCode int, responseBody []byte) bool {
	if s == nil || account == nil || s.rateLimitService == nil {
		return false
	}
	if (s.rateLimitService.settingService != nil && !s.rateLimitService.settingService.IsOpenAITeamLinkedResolverEnabled(stateCtx)) ||
		account.Platform != PlatformOpenAI ||
		!IsOpenAITeamWorkspaceDeactivated(statusCode, responseBody) ||
		strings.TrimSpace(account.GetChatGPTAccountID()) == "" {
		return false
	}
	teamID := account.GetChatGPTAccountID()
	active, err := s.rateLimitService.HasActiveOpenAITeamBlockForTeam(stateCtx, teamID)
	if err != nil {
		slog.Error("openai_team_workspace_durable_state_check_failed", "account_id", account.ID, "team_id", teamID, "error", err)
		s.BlockAccountScheduling(account, time.Now().Add(openAITeamRuntimeBlockRecheckInterval), "team_workspace_persistence_failed")
	} else if active {
		until := time.Now().Add(openAITeamBlockTTL)
		s.BlockOpenAITeamScheduling(teamID, until)
		s.BlockAccountScheduling(account, until, "team_workspace_deactivated")
	} else {
		// A duplicate response ID can point at an already-cleared event.
		// Do not recreate an unbounded Team cache entry from stale evidence.
		s.BlockAccountScheduling(account, time.Now().Add(openAITeamRuntimeBlockRecheckInterval), "team_workspace_stale_duplicate")
	}
	return true
}

func (s *OpenAIGatewayService) handleOpenAIAccountUpstreamError(ctx context.Context, account *Account, statusCode int, headers http.Header, responseBody []byte, requestedModel ...string) bool {
	// Any non-2xx upstream HTTP response means the model request was actually sent.
	if s != nil {
		scheduleOpenCodeGoUsageActivity(s.deferredService, account)
	}
	if account != nil && account.Platform == PlatformGrok && isGrokContentPolicyRejection(statusCode, responseBody) {
		return false
	}
	if account != nil && account.Platform == PlatformOpenAI && isOpenAIContextWindowError("", responseBody) {
		return false
	}
	stateCtx, cancel := openAIAccountStateContext(ctx)
	defer cancel()
	if ctx != nil && ctx.Err() != nil {
		stateCtx = context.WithValue(stateCtx, ollamaCloudUsageSuppressActivityKey{}, true)
	}

	// Team 联动熔断必须先于容量削减、model-not-found、图片限流与临时不可调度规则的早退。
	if s != nil && account != nil && s.rateLimitService != nil {
		if teamAlreadyHandled, _ := ctx.Value(openAITeamDeactivationHandledContextKey{}).(bool); teamAlreadyHandled {
			if !s.applyOpenAITeamRuntimeBlock(stateCtx, account, statusCode, responseBody) {
				s.BlockAccountScheduling(account, time.Time{}, "upstream_disable")
			}
			return true
		}
		if s.rateLimitService.HandleOpenAITeamWorkspaceDeactivation(stateCtx, account, statusCode, headers, responseBody) {
			if !s.applyOpenAITeamRuntimeBlock(stateCtx, account, statusCode, responseBody) {
				s.BlockAccountScheduling(account, time.Time{}, "upstream_disable")
			}
			return true
		}
	}

	// Capacity shedding describes this request, not account health. Keep the
	// account schedulable while the request-local retry budget handles recovery,
	// unless an explicit model-scoped cooldown rule matches the actual error.
	if account != nil && account.Platform == PlatformOpenAI && isOpenAIRequestScopedCapacityShed("", responseBody) {
		model := firstRequestedModel(requestedModel)
		if s != nil && s.rateLimitService != nil && model != "" {
			modelCtx := withUpstreamErrorCanonicalModel(stateCtx, model)
			return s.rateLimitService.HandleOpenAICapacityShedModelCooldown(modelCtx, account, statusCode, responseBody)
		}
		return false
	}

	// Self-built images requests always carry a matching image_generation tool, so a
	// "tool choice not found in 'tools'" 400 means upstream revoked this account's
	// image capability. Gated on the self-built marker: passthrough clients control
	// their own tools/tool_choice and could otherwise poison a healthy account.
	if isOpenAIImagesSelfBuiltRequest(ctx) && isOpenAIImageCapabilityLossError(statusCode, responseBody) {
		if s != nil && s.rateLimitService != nil {
			_ = s.rateLimitService.HandleOpenAIImageCapabilityLoss(stateCtx, account, statusCode, responseBody)
		}
		return false
	}

	// Image generation 429s only cool down the openai:image_generation scope
	// and must not park the whole OpenAI account for text requests.
	if account != nil && account.Platform == PlatformOpenAI && isOpenAIImageRateLimitError(statusCode, responseBody) {
		if s != nil && s.rateLimitService != nil {
			_ = s.rateLimitService.HandleOpenAIImageRateLimit(stateCtx, account, statusCode, headers, responseBody)
		}
		return false
	}

	// Spark OAuth 429s only cool down the Spark model scope so normal Codex
	// models on the same account remain schedulable.
	if statusCode == http.StatusTooManyRequests && isOpenAIOAuthAccount(account) &&
		len(requestedModel) > 0 && isCodexSparkModel(requestedModel[0]) &&
		(account == nil || !account.IsPoolMode()) {
		if s != nil && s.rateLimitService != nil {
			_ = s.rateLimitService.HandleOpenAICodexSparkRateLimit(stateCtx, account, requestedModel[0], statusCode, headers, responseBody)
		}
		return false
	}

	if statusCode == http.StatusTooManyRequests && (account == nil || !account.IsPoolMode()) {
		s.markOpenAIOAuth429RateLimited(stateCtx, account, headers, responseBody)
	}
	if s == nil || account == nil || s.rateLimitService == nil {
		return false
	}
	outcome := &upstreamErrorOutcome{}
	stateCtx = context.WithValue(stateCtx, upstreamErrorOutcomeKey{}, outcome)
	shouldDisable := s.rateLimitService.HandleUpstreamError(stateCtx, account, statusCode, headers, responseBody, requestedModel...)
	if outcome.modelOnly {
		return shouldDisable
	}
	if shouldDisable {
		if !s.applyOpenAITeamRuntimeBlock(stateCtx, account, statusCode, responseBody) {
			s.BlockAccountScheduling(account, time.Time{}, "upstream_disable")
		}
	} else if !(account.IsPoolMode() && !account.IsCustomErrorCodesEnabled()) &&
		account.Platform == PlatformOpenAI && account.Type == AccountTypeAPIKey &&
		shouldCooldownOpenAITransientUpstreamError(statusCode, responseBody) {
		model := firstRequestedModel(requestedModel)
		if model != "" {
			decision := s.recordOpenAIAccountModelTransientFailure(account, model, time.Now())
			if decision.FailureStreak > 0 {
				slog.Warn("openai_model_transient_state",
					"account_id", account.ID,
					"model", openAIAccountModelTransientModel(model),
					"failure_streak", decision.FailureStreak,
					"cooldown_ms", decision.Cooldown.Milliseconds(),
					"block_scope", "account_model",
				)
			}
		}
	}
	return shouldDisable
}

func shouldCooldownOpenAITransientUpstreamError(statusCode int, responseBody []byte) bool {
	switch statusCode {
	case http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout, 520, 521, 522, 523, 524:
		return true
	case http.StatusBadRequest:
		return isOpenAITransientProcessingError(statusCode, "", responseBody)
	default:
		return false
	}
}

func canonicalOpenAIAccountSchedulingModel(account *Account, requestedModel string) string {
	model := strings.TrimSpace(requestedModel)
	if account == nil || model == "" {
		return model
	}
	if mapped := strings.TrimSpace(account.GetMappedModel(model)); mapped != "" {
		return mapped
	}
	return model
}

// CanonicalOpenAIAccountSchedulingModel returns the canonical model key used
// for account+model transient failure tracking and scheduling (V12-R107).
func CanonicalOpenAIAccountSchedulingModel(account *Account, requestedModel string) string {
	return canonicalOpenAIAccountSchedulingModel(account, requestedModel)
}

func (s *OpenAIGatewayService) markOpenAIOAuth429RateLimited(ctx context.Context, account *Account, headers http.Header, responseBody []byte) {
	if s == nil || !isOpenAIOAuthAccount(account) || account.IsShadow() {
		return
	}
	s.recordOpenAIOAuth429()
	disposition, resetAt := classifyOpenAIOAuth429(headers, responseBody)
	// While the gateway's same-account retry window is active for a transient
	// 429, do not park the account. Genuine 5h/7d quota exhaustion or explicit
	// quota reset signals pause the account immediately.
	if disposition == openAIOAuth429Transient && s.openAIOAuth429RetryWindowActive(account) {
		return
	}

	now := time.Now()
	cooldownUntil := now.Add(openAIOAuth429FallbackCooldown)
	if resetAt != nil && resetAt.After(now) {
		cooldownUntil = *resetAt
	} else if s.rateLimitService != nil {
		// 没有配额耗尽信号时只能使用可配置的 429 兜底冷却；兜底被关闭则清窗口且不阻塞账号。
		cooldown, ok := s.rateLimitService.get429FallbackCooldown(ctx, account)
		if !ok || cooldown <= 0 {
			s.openaiOAuth429RetryStartedAt.Delete(account.ID)
			return
		}
		cooldownUntil = now.Add(cooldown)
	}
	s.BlockAccountScheduling(account, cooldownUntil, "429")
	// The window is exhausted and the account is parked; a future 429 after the
	// cooldown must start a fresh retry window.
	s.openaiOAuth429RetryStartedAt.Delete(account.ID)
}

// shouldRetryOpenAIOAuth429OnSameAccount reports whether a 429 should keep the
// request on this OpenAI OAuth-like account instead of switching. Shadow
// accounts, API-key accounts, disabled-account 429s, and accounts already
// parked by the runtime blocker never participate.
func (s *OpenAIGatewayService) shouldRetryOpenAIOAuth429OnSameAccount(account *Account, statusCode int, shouldDisable bool) bool {
	if shouldDisable || statusCode != http.StatusTooManyRequests || !isOpenAIOAuth429RetryEligible(account) {
		return false
	}
	if s.isOpenAIAccountRuntimeBlocked(account) {
		return false
	}
	return s.openAIOAuth429RetryWindowActive(account)
}

func (s *OpenAIGatewayService) shouldRetryOpenAIOAuth429OnSameAccountWithResponse(
	account *Account,
	statusCode int,
	shouldDisable bool,
	headers http.Header,
	responseBody []byte,
) bool {
	if !s.shouldRetryOpenAIOAuth429OnSameAccount(account, statusCode, shouldDisable) {
		return false
	}
	disposition, _ := classifyOpenAIOAuth429(headers, responseBody)
	return disposition == openAIOAuth429Transient
}

// ShouldRetryOpenAIOAuth429 lets RateLimitService defer persistent account
// cooldown until the gateway's same-account retry window is exhausted.
func (s *OpenAIGatewayService) ShouldRetryOpenAIOAuth429(account *Account, headers http.Header, responseBody []byte) bool {
	if s == nil || !isOpenAIOAuth429RetryEligible(account) || s.isOpenAIAccountRuntimeBlocked(account) {
		return false
	}
	disposition, _ := classifyOpenAIOAuth429(headers, responseBody)
	if disposition != openAIOAuth429Transient {
		return false
	}
	return s.openAIOAuth429RetryWindowActive(account)
}

// isOpenAIOAuth429RetryEligible is the shared gate for the same-account 429
// retry window: only ordinary (non-shadow, non-passthrough) OpenAI
// OAuth/SetupToken accounts participate. API-key, shadow, runtime-blocked and
// passthrough accounts keep their existing immediate cooldown behavior.
func isOpenAIOAuth429RetryEligible(account *Account) bool {
	if !isOpenAIOAuthAccount(account) || account.IsShadow() {
		return false
	}
	return !account.IsOpenAIPassthroughEnabled()
}

// openAIOAuth429RetryWindowActive returns true while the current 429 retry
// window for the account is still open, starting it on first observation.
func (s *OpenAIGatewayService) openAIOAuth429RetryWindowActive(account *Account) bool {
	if s == nil || !isOpenAIOAuth429RetryEligible(account) {
		return false
	}
	now := time.Now()
	value, _ := s.openaiOAuth429RetryStartedAt.LoadOrStore(account.ID, now)
	startedAt, ok := value.(time.Time)
	if !ok {
		s.openaiOAuth429RetryStartedAt.Store(account.ID, now)
		startedAt = now
	}
	return now.Before(startedAt.Add(openAIOAuth429RetryWindow))
}

// openAIOAuth429RetryDeadline returns the absolute end of the current retry
// window, or the zero time when no window is active.
func (s *OpenAIGatewayService) openAIOAuth429RetryDeadline(account *Account) time.Time {
	if s == nil || !isOpenAIOAuth429RetryEligible(account) {
		return time.Time{}
	}
	value, ok := s.openaiOAuth429RetryStartedAt.Load(account.ID)
	if !ok {
		return time.Time{}
	}
	startedAt, ok := value.(time.Time)
	if !ok {
		return time.Time{}
	}
	return startedAt.Add(openAIOAuth429RetryWindow)
}

// openAIOAuth429SameAccountRetryDelay computes the bounded wait before the next
// same-account retry: a 500ms floor, honoring Retry-After but capped at 8s and
// never past the window deadline.
func openAIOAuth429SameAccountRetryDelay(headers http.Header, deadline time.Time) time.Duration {
	delay := openAIOAuth429RetryDelay
	now := time.Now()
	if resetAt := parseRetryAfterResetTime(headers, now); resetAt != nil && resetAt.After(now) {
		delay = resetAt.Sub(now)
	}
	if delay > openAIOAuth429MaxRetryDelay {
		delay = openAIOAuth429MaxRetryDelay
	}
	if remaining := time.Until(deadline); !deadline.IsZero() && delay > remaining {
		delay = remaining
	}
	if delay < 0 {
		return 0
	}
	return delay
}

func (s *OpenAIGatewayService) openAIAccountRuntimeBlockLock(accountID int64) *sync.Mutex {
	actual, _ := s.openaiAccountRuntimeBlockLocks.LoadOrStore(accountID, &sync.Mutex{})
	mu, ok := actual.(*sync.Mutex)
	if !ok {
		mu = &sync.Mutex{}
		s.openaiAccountRuntimeBlockLocks.Store(accountID, mu)
	}
	return mu
}

func (s *OpenAIGatewayService) blockAccountSchedulingLocked(account *Account, until time.Time, _ string) (uint64, bool) {
	generation := s.openaiAccountRuntimeBlockSequence.Add(1)
	s.openaiAccountRuntimeBlockGeneration.Store(account.ID, generation)
	blockUntil := until
	if blockUntil.IsZero() || !blockUntil.After(time.Now()) {
		blockUntil = time.Now().Add(openAIStopSchedulingBridgeCooldown)
	}
	for {
		current, loaded := s.openaiAccountRuntimeBlockUntil.Load(account.ID)
		if !loaded {
			actual, stored := s.openaiAccountRuntimeBlockUntil.LoadOrStore(account.ID, blockUntil)
			if !stored {
				return generation, true
			}
			current = actual
		}
		currentUntil, ok := current.(time.Time)
		if !ok || currentUntil.IsZero() {
			if s.openaiAccountRuntimeBlockUntil.CompareAndSwap(account.ID, current, blockUntil) {
				return generation, true
			}
			continue
		}
		if !blockUntil.After(currentUntil) {
			return generation, false
		}
		if s.openaiAccountRuntimeBlockUntil.CompareAndSwap(account.ID, current, blockUntil) {
			return generation, true
		}
	}
}

func (s *OpenAIGatewayService) BlockAccountScheduling(account *Account, until time.Time, reason string) {
	if s == nil || !isOpenAIAccount(account) {
		return
	}
	mu := s.openAIAccountRuntimeBlockLock(account.ID)
	mu.Lock()
	defer mu.Unlock()
	_, _ = s.blockAccountSchedulingLocked(account, until, reason)
}

func (s *OpenAIGatewayService) ClearAccountSchedulingBlock(accountID int64) {
	if s == nil || accountID <= 0 {
		return
	}
	mu := s.openAIAccountRuntimeBlockLock(accountID)
	mu.Lock()
	defer mu.Unlock()
	s.openaiAccountRuntimeBlockUntil.Delete(accountID)
	s.openaiOAuth429RetryStartedAt.Delete(accountID)
	s.openaiAccountRuntimeBlockGeneration.Store(accountID, s.openaiAccountRuntimeBlockSequence.Add(1))
}

func (s *OpenAIGatewayService) isOpenAIAccountRuntimeBlocked(account *Account) bool {
	if s == nil || !isOpenAIAccount(account) {
		return false
	}
	if s.isOpenAITeamRuntimeBlocked(account) {
		return true
	}
	mu := s.openAIAccountRuntimeBlockLock(account.ID)
	mu.Lock()
	defer mu.Unlock()
	value, ok := s.openaiAccountRuntimeBlockUntil.Load(account.ID)
	if !ok {
		return false
	}
	cooldownUntil, ok := value.(time.Time)
	if !ok || cooldownUntil.IsZero() {
		s.openaiAccountRuntimeBlockUntil.Delete(account.ID)
		s.openaiAccountRuntimeBlockGeneration.Store(account.ID, s.openaiAccountRuntimeBlockSequence.Add(1))
		return false
	}
	if time.Now().Before(cooldownUntil) {
		return true
	}
	s.openaiAccountRuntimeBlockUntil.Delete(account.ID)
	s.openaiAccountRuntimeBlockGeneration.Store(account.ID, s.openaiAccountRuntimeBlockSequence.Add(1))
	return false
}

func (s *OpenAIGatewayService) getOpenAIAccountModelTransientState() *openAIAccountModelTransientState {
	if s == nil {
		return nil
	}
	s.openaiModelTransientOnce.Do(func() {
		if s.openaiModelTransient == nil {
			s.openaiModelTransient = newOpenAIAccountModelTransientState(openAIModelTransientDefaultMax)
		}
	})
	return s.openaiModelTransient
}

func openAIAccountModelTransientModel(canonicalModel string) string {
	return normalizeOpenAIAccountModelTransientModel(canonicalModel)
}

func (s *OpenAIGatewayService) recordOpenAIAccountModelTransientFailure(account *Account, canonicalModel string, now time.Time) openAIAccountModelTransientDecision {
	if s == nil || account == nil {
		return openAIAccountModelTransientDecision{}
	}
	state := s.getOpenAIAccountModelTransientState()
	if state == nil {
		return openAIAccountModelTransientDecision{}
	}
	return state.recordFailure(account.ID, openAIAccountModelTransientModel(canonicalModel), now)
}

func (s *OpenAIGatewayService) clearOpenAIAccountModelTransientState(accountID int64, model string) {
	state := s.getOpenAIAccountModelTransientState()
	if state == nil {
		return
	}
	state.recordSuccess(accountID, model)
}

func (s *OpenAIGatewayService) isOpenAIAccountModelRuntimeBlocked(account *Account, requestedModel string) bool {
	if s == nil || account == nil {
		return false
	}
	state := s.getOpenAIAccountModelTransientState()
	if state == nil {
		return false
	}
	canonicalModel := canonicalOpenAIAccountSchedulingModel(account, requestedModel)
	return state.isBlocked(account.ID, openAIAccountModelTransientModel(canonicalModel), time.Now())
}

func (s *OpenAIGatewayService) isOpenAIAccountRequestRuntimeBlocked(account *Account, requestedModel string) bool {
	return s != nil && (s.isOpenAIAccountRuntimeBlocked(account) || s.isOpenAIAccountModelRuntimeBlocked(account, requestedModel))
}

// BlockOpenAITeamScheduling immediately protects all local scheduler
// snapshots while the database transaction and outbox propagate cross-instance.
func (s *OpenAIGatewayService) BlockOpenAITeamScheduling(teamID string, until time.Time) {
	if s == nil || strings.TrimSpace(teamID) == "" || until.IsZero() {
		return
	}
	teamID = strings.TrimSpace(teamID)
	recheckAt := time.Now().Add(openAITeamRuntimeBlockRecheckInterval)
	if current, ok := s.openaiTeamRuntimeBlockUntil.Load(teamID); ok {
		if currentUntil, ok := current.(time.Time); ok && currentUntil.After(recheckAt) {
			return
		}
	}
	s.openaiTeamRuntimeBlockUntil.Store(teamID, recheckAt)
}

// ClearOpenAITeamScheduling removes a durable Team block that has just passed
// a successful probe. The durable transaction is the source of truth; this
// only releases the local fast-path cache after that transaction committed.
func (s *OpenAIGatewayService) ClearOpenAITeamScheduling(teamID string) {
	if s == nil || strings.TrimSpace(teamID) == "" {
		return
	}
	s.openaiTeamRuntimeBlockUntil.Delete(strings.TrimSpace(teamID))
}

func (s *OpenAIGatewayService) isOpenAITeamRuntimeBlocked(account *Account) bool {
	if s == nil || account == nil {
		return false
	}
	teamID := strings.TrimSpace(account.GetChatGPTAccountID())
	if teamID == "" {
		return false
	}
	value, ok := s.openaiTeamRuntimeBlockUntil.Load(teamID)
	if !ok {
		return false
	}
	nextCheckAt, ok := value.(time.Time)
	if !ok {
		return true
	}
	if time.Now().Before(nextCheckAt) {
		return true
	}
	if s.rateLimitService == nil {
		return true
	}
	checkCtx, cancel := context.WithTimeout(context.Background(), openAIAccountStateUpdateTimeout)
	defer cancel()
	active, err := s.rateLimitService.HasActiveOpenAITeamBlockForTeam(checkCtx, teamID)
	if err != nil {
		slog.Warn("openai_team_runtime_block_recheck_failed", "team_id", teamID, "error", err)
		s.openaiTeamRuntimeBlockUntil.Store(teamID, time.Now().Add(openAITeamRuntimeBlockRecheckInterval))
		return true
	}
	if !active {
		s.openaiTeamRuntimeBlockUntil.Delete(teamID)
		return false
	}
	s.openaiTeamRuntimeBlockUntil.Store(teamID, time.Now().Add(openAITeamRuntimeBlockRecheckInterval))
	return true
}

func (s *OpenAIGatewayService) recordOpenAIOAuth429() {
	if s == nil {
		return
	}
	now := time.Now()
	windowStart := s.openaiOAuth429WindowStartUnixNano.Load()
	if windowStart == 0 || now.Sub(time.Unix(0, windowStart)) >= openAIOAuth429StormWindow {
		if s.openaiOAuth429WindowStartUnixNano.CompareAndSwap(windowStart, now.UnixNano()) {
			s.openaiOAuth429WindowCount.Store(1)
			return
		}
	}
	s.openaiOAuth429WindowCount.Add(1)
}

func (s *OpenAIGatewayService) isOpenAIOAuth429Storm() bool {
	if s == nil {
		return false
	}
	windowStart := s.openaiOAuth429WindowStartUnixNano.Load()
	if windowStart == 0 || time.Since(time.Unix(0, windowStart)) >= openAIOAuth429StormWindow {
		return false
	}
	return s.openaiOAuth429WindowCount.Load() >= openAIOAuth429StormThreshold
}

func (s *OpenAIGatewayService) ShouldStopOpenAIOAuth429Failover(
	account *Account,
	statusCode int,
	failedSwitches int,
	state *OpenAIOAuth429FailoverState,
) bool {
	if failedSwitches < openAIOAuth429StormMaxAccountSwitches {
		return false
	}
	if state != nil && state.grokOAuth429FollowupPending {
		return true
	}
	if isGrokOAuthAccount(account) {
		if state == nil {
			return statusCode == http.StatusTooManyRequests && failedSwitches >= 2
		}
		if statusCode == http.StatusTooManyRequests {
			state.grokOAuth429FollowupPending = true
		}
		return false
	}
	if statusCode != http.StatusTooManyRequests || !isOpenAIOAuthAccount(account) {
		return false
	}
	// Stop after the bounded next-account budget. A global 429 storm remains an
	// additional early-stop signal for telemetry-driven protection.
	return s.isOpenAIOAuth429Storm() || failedSwitches >= openAIOAuth429MaxAccountAttempts
}
