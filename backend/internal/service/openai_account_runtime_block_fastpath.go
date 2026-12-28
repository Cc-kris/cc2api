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

func (s *OpenAIGatewayService) handleOpenAIAccountUpstreamError(ctx context.Context, account *Account, statusCode int, headers http.Header, responseBody []byte, requestedModel ...string) bool {
	// Any non-2xx upstream HTTP response means the model request was actually sent.
	if s != nil {
		scheduleOpenCodeGoUsageActivity(s.deferredService, account)
	}
	if account != nil && account.Platform == PlatformGrok && isGrokContentPolicyRejection(statusCode, responseBody) {
		return false
	}
	stateCtx, cancel := openAIAccountStateContext(ctx)
	defer cancel()
	if ctx != nil && ctx.Err() != nil {
		stateCtx = context.WithValue(stateCtx, ollamaCloudUsageSuppressActivityKey{}, true)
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
		if (s.rateLimitService.settingService == nil || s.rateLimitService.settingService.IsOpenAITeamLinkedResolverEnabled(stateCtx)) && account.Platform == PlatformOpenAI && IsOpenAITeamWorkspaceDeactivated(statusCode, responseBody) && strings.TrimSpace(account.GetChatGPTAccountID()) != "" {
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
		} else {
			s.BlockAccountScheduling(account, time.Time{}, "upstream_disable")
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

func (s *OpenAIGatewayService) markOpenAIOAuth429RateLimited(ctx context.Context, account *Account, headers http.Header, responseBody []byte) {
	if s == nil || !isOpenAIOAuthAccount(account) {
		return
	}
	s.recordOpenAIOAuth429()
	// While the gateway's same-account retry window is active, do not park the
	// account: doing so would make the next same-account retry ineligible and
	// silently turn same-account recovery into an account switch.
	if s.openAIOAuth429RetryWindowActive(account) {
		return
	}

	now := time.Now()
	cooldownUntil := now.Add(openAIOAuth429FallbackCooldown)
	if s.rateLimitService != nil {
		if resetAt := s.rateLimitService.calculateOpenAI429ResetTime(headers); resetAt != nil && resetAt.After(now) {
			cooldownUntil = *resetAt
		} else if resetUnix := parseOpenAIRateLimitResetTime(responseBody); resetUnix != nil {
			if resetAt := time.Unix(*resetUnix, 0); resetAt.After(now) {
				cooldownUntil = resetAt
			}
		} else {
			// 没有配额耗尽信号时只能使用可配置的 429 兜底冷却；兜底被关闭则不阻塞账号。
			cooldown, ok := s.rateLimitService.get429FallbackCooldown(ctx, account)
			if !ok || cooldown <= 0 {
				return
			}
			cooldownUntil = now.Add(cooldown)
		}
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

// ShouldRetryOpenAIOAuth429 lets RateLimitService defer persistent account
// cooldown until the gateway's same-account retry window is exhausted.
func (s *OpenAIGatewayService) ShouldRetryOpenAIOAuth429(account *Account, _ http.Header, _ []byte) bool {
	if s == nil || !isOpenAIOAuth429RetryEligible(account) || s.isOpenAIAccountRuntimeBlocked(account) {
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
