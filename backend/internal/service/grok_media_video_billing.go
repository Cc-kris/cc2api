package service

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

// GrokVideoBillingSnapshot contains only immutable create-time billing inputs.
// No request content, credential, or delivery URL is persisted.
type GrokVideoBillingSnapshot struct {
	Model         string `json:"model"`
	BillingModel  string `json:"billing_model"`
	UpstreamModel string `json:"upstream_model"`
	Resolution    string `json:"resolution"`
	Duration      int    `json:"duration_seconds"`
}

type GrokVideoTaskBinding struct {
	AccountID        int64
	CreatedAt        time.Time
	FirstCompletedAt time.Time
	Billing          *GrokVideoBillingSnapshot // nil: legacy, may already have been billed on create
}

type grokVideoBillingRepository interface {
	CreateGrokVideoTaskWithBilling(context.Context, int64, int64, *int64, string, int64, GrokVideoBillingSnapshot) error
	GetGrokVideoTaskBinding(context.Context, int64, int64, *int64, string) (*GrokVideoTaskBinding, error)
	ObserveGrokVideoTaskCompletion(context.Context, int64, int64, *int64, string, int64, time.Time) (time.Time, error)
}

func (s *OpenAIGatewayService) BindGrokMediaVideoTask(ctx context.Context, apiKey *APIKey, userID int64, accountID int64, result *OpenAIForwardResult, originalModel string) error {
	repo, ok := s.usageLogRepo.(grokVideoBillingRepository)
	if !ok || apiKey == nil || result == nil || strings.TrimSpace(result.ResponseID) == "" {
		return errors.New("grok video task binding unavailable")
	}
	snapshot := GrokVideoBillingSnapshot{
		Model: firstNonEmpty(originalModel, result.Model), BillingModel: firstNonEmpty(result.BillingModel, result.Model),
		UpstreamModel: result.UpstreamModel, Resolution: result.VideoResolution, Duration: result.VideoDurationSeconds,
	}
	if snapshot.Model == "" || snapshot.BillingModel == "" || snapshot.Resolution == "" || snapshot.Duration <= 0 {
		return errors.New("grok video task billing parameters missing")
	}
	if err := repo.CreateGrokVideoTaskWithBilling(ctx, apiKey.ID, userID, apiKey.GroupID, result.ResponseID, accountID, snapshot); err != nil {
		return err
	}
	s.cacheGrokVideoTaskOwner(ctx, apiKey.GroupID, result.ResponseID, userID, apiKey.ID, accountID)
	return nil
}

// ResolveGrokMediaVideoTask always checks the durable tenant binding. Redis
// is only a scheduler hint and cannot authorize a lookup or select a new owner.
func (s *OpenAIGatewayService) ResolveGrokMediaVideoTask(ctx context.Context, groupID *int64, requestID string, userID, apiKeyID int64) (*GrokVideoTaskBinding, error) {
	repo, ok := s.usageLogRepo.(grokVideoBillingRepository)
	if !ok {
		return nil, ErrUsageLogNotFound
	}
	binding, err := repo.GetGrokVideoTaskBinding(ctx, apiKeyID, userID, groupID, requestID)
	if err != nil && ctx.Err() == nil && !errors.Is(err, ErrUsageLogNotFound) &&
		!errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		// Retry the same scoped read before the handler can observe completion or bill.
		binding, err = repo.GetGrokVideoTaskBinding(ctx, apiKeyID, userID, groupID, requestID)
	}
	if err != nil {
		return nil, err
	}
	if binding == nil || binding.AccountID <= 0 {
		return nil, ErrUsageLogNotFound
	}
	s.cacheGrokVideoTaskOwner(ctx, groupID, requestID, userID, apiKeyID, binding.AccountID)
	return binding, nil
}

func (s *OpenAIGatewayService) cacheGrokVideoTaskOwner(ctx context.Context, groupID *int64, requestID string, userID, apiKeyID, accountID int64) {
	if s.cache == nil {
		return
	}
	cacheKey := s.openAISessionCacheKey(GrokMediaVideoRequestSessionHash(requestID, userID, apiKeyID))
	if cacheKey != "" {
		_ = s.cache.SetSessionAccountID(ctx, derefGroupID(groupID), cacheKey, accountID, s.openAIWSSessionStickyTTL())
	}
}

// SelectGrokMediaVideoTaskAccount selects the DB-bound account only, including
// when Redis has lost its sticky key. It never falls through to load balancing.
func (s *OpenAIGatewayService) SelectGrokMediaVideoTaskAccount(ctx context.Context, groupID *int64, accountID int64) (*AccountSelectionResult, OpenAIAccountScheduleDecision, error) {
	decision := OpenAIAccountScheduleDecision{Layer: openAIAccountScheduleLayerSessionSticky}
	if s.accountRepo == nil {
		return nil, decision, ErrNoAvailableAccounts
	}
	account, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil {
		return nil, decision, err
	}
	if account == nil || account.ID != accountID || !openAIStickyAccountMatchesGroup(account, groupID) ||
		!isOpenAICompatibleAccountEligibleForRequest(ctx, account, PlatformGrok, "", false, "") ||
		(s.rateLimitService != nil && s.rateLimitService.ApplyAccountSchedulingThreshold(ctx, account)) ||
		s.isOpenAIAccountRuntimeBlocked(account) || s.isOpenAIProxyStreamQuarantined(ctx, account) {
		return nil, decision, ErrNoAvailableAccounts
	}
	if _, blocked := s.grokFreeQuota.blocked(s.cfg, s.usageLogRepo, []Account{*account})[accountID]; blocked {
		return nil, decision, ErrNoAvailableAccounts
	}
	decision.StickySessionHit, decision.SelectedAccountID, decision.SelectedAccountType = true, account.ID, account.Type
	if acquired, err := s.tryAcquireAccountSlot(ctx, account.ID, account.Concurrency); err == nil && acquired != nil && acquired.Acquired {
		return &AccountSelectionResult{Account: account, Acquired: true, ReleaseFunc: acquired.ReleaseFunc}, decision, nil
	}
	cfg := s.schedulingConfig()
	if s.concurrencyService == nil {
		return nil, decision, ErrNoAvailableAccounts
	}
	return &AccountSelectionResult{Account: account, WaitPlan: &AccountWaitPlan{
		AccountID: account.ID, MaxConcurrency: account.Concurrency,
		Timeout: cfg.StickySessionWaitTimeout, MaxWaiting: cfg.StickySessionMaxWaiting,
	}}, decision, nil
}

// grokVideoTaskCompleted requires a matching terminal status and a validated
// locator or a media download already delivered from the bound account.
func grokVideoTaskCompleted(statusBody []byte, requestID string, deliverable bool) bool {
	if !deliverable || !gjson.ValidBytes(statusBody) {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(gjson.GetBytes(statusBody, "status").String())) {
	case "done":
	default:
		return false
	}
	if responseID := extractGrokMediaVideoRequestID(statusBody); responseID != "" && responseID != requestID {
		return false
	}
	return true
}

// NeedsSettlement reports whether a lookup observed deliverable completion for
// a task created under deferred billing. The database deduplicates attempts.
func (b *GrokVideoTaskBinding) NeedsSettlement(result *OpenAIForwardResult) bool {
	return b != nil && b.Billing != nil && result != nil && !result.grokVideoCompletedAt.IsZero()
}

// ObserveGrokVideoCompletion persists timing before submitting async usage.
func (s *OpenAIGatewayService) ObserveGrokVideoCompletion(ctx context.Context, key *APIKey, userID int64, taskID string, binding *GrokVideoTaskBinding, result *OpenAIForwardResult) error {
	if !binding.NeedsSettlement(result) || !binding.FirstCompletedAt.IsZero() {
		return nil
	}
	repo, ok := s.usageLogRepo.(grokVideoBillingRepository)
	if !ok || key == nil {
		return errors.New("grok video completion repository unavailable")
	}
	dbCtx, cancel := detachedBillingContext(ctx)
	defer cancel()
	first, err := repo.ObserveGrokVideoTaskCompletion(dbCtx, key.ID, userID, key.GroupID, taskID, binding.AccountID, result.grokVideoCompletedAt)
	if err != nil {
		return err
	}
	binding.FirstCompletedAt = first
	return nil
}

// RecordGrokVideoCompletionUsage attempts settlement only for a completed task
// with a new-format snapshot. A failed attempt retains the binding for a later
// lookup. The DB's usage transaction, not Redis or a poll request ID, fences the
// debit even when two status/content polls race or pricing changes after success.
func (s *OpenAIGatewayService) RecordGrokVideoCompletionUsage(ctx context.Context, input OpenAIRecordUsageInput, binding *GrokVideoTaskBinding, taskID string) error {
	if !binding.NeedsSettlement(input.Result) {
		return nil
	}
	if input.APIKey == nil || input.User == nil || input.Account == nil || input.Account.Platform != PlatformGrok || input.Account.ID != binding.AccountID ||
		strings.TrimSpace(taskID) == "" || s.usageBillingRepo == nil {
		return errors.New("grok video settlement is missing its owner or durable billing repository")
	}
	snapshot := binding.Billing
	// Do not let the generic video calculator turn an absent duration into
	// its default or write a durable dedup key for an incomplete settlement.
	if snapshot.Duration <= 0 {
		return errors.New("grok video settlement is missing a positive billed duration")
	}
	result := *input.Result
	result.ResponseID = taskID
	result.Model, result.BillingModel, result.UpstreamModel = snapshot.Model, snapshot.BillingModel, snapshot.UpstreamModel
	result.VideoCount, result.VideoResolution, result.VideoDurationSeconds = 1, snapshot.Resolution, snapshot.Duration
	result.ImageCount = 0
	result.Usage = OpenAIUsage{}
	if binding.FirstCompletedAt.IsZero() {
		return errors.New("grok video completion observation was not persisted")
	}
	result.Duration = grokVideoSettlementDuration(binding.CreatedAt, binding.FirstCompletedAt, result.Duration)
	input.Result = &result
	input.OriginalModel = snapshot.Model
	input.ChannelMappedModel = snapshot.BillingModel
	scope := fmt.Sprintf("grok-video:v1:%d:%d:%d:%s", input.APIKey.ID, input.User.ID, derefGroupID(input.APIKey.GroupID), strings.TrimSpace(taskID))
	hash := sha256.Sum256([]byte(scope))
	// Keep the namespaced key within the 64-character usage_logs column.
	input.grokVideoSettlementID = "grok-video:" + base64.RawURLEncoding.EncodeToString(hash[:])
	input.RequestPayloadHash = hex.EncodeToString(hash[:])
	return s.RecordUsage(ctx, &input)
}

func grokVideoSettlementDuration(createdAt, completedAt time.Time, pollDuration time.Duration) time.Duration {
	if createdAt.IsZero() || completedAt.IsZero() || completedAt.Before(createdAt) {
		return pollDuration
	}
	return completedAt.Sub(createdAt)
}
