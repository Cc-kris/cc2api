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
	AccountID int64
	CreatedAt time.Time
	Billing   *GrokVideoBillingSnapshot // nil: legacy, may already have been billed on create
}

type grokVideoBillingRepository interface {
	CreateGrokVideoTaskWithBilling(context.Context, int64, int64, *int64, string, int64, GrokVideoBillingSnapshot) error
	GetGrokVideoTaskBinding(context.Context, int64, int64, *int64, string) (*GrokVideoTaskBinding, error)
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

// grokVideoTaskCompleted checks for a matching terminal status and either a
// deliverable URL or a successful download from the bound account's content endpoint.
func grokVideoTaskCompleted(statusBody []byte, requestID string, contentDelivered bool) bool {
	if !gjson.ValidBytes(statusBody) {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(gjson.GetBytes(statusBody, "status").String())) {
	case "done", "completed":
	default:
		return false
	}
	if responseID := extractGrokMediaVideoRequestID(statusBody); responseID != "" && responseID != requestID {
		return false
	}
	if contentDelivered {
		return true
	}
	content := gjson.GetBytes(statusBody, "video.url")
	if content.Type != gjson.String {
		return false
	}
	// Use the existing content path's URL rules, including a relay's protected URL.
	signedURL, err := grokMediaSignedVideoContentURL(statusBody, requestID)
	return err == nil && (signedURL != "" || isGrokMediaVideoContentURL(content.String(), requestID))
}

// NeedsSettlement reports whether a lookup observed deliverable completion for
// a task created under deferred billing. The database deduplicates attempts.
func (b *GrokVideoTaskBinding) NeedsSettlement(result *OpenAIForwardResult) bool {
	return b != nil && b.Billing != nil && result != nil && result.grokVideoCompleted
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
	result := *input.Result
	result.ResponseID = taskID
	result.Model, result.BillingModel, result.UpstreamModel = snapshot.Model, snapshot.BillingModel, snapshot.UpstreamModel
	result.VideoCount, result.VideoResolution, result.VideoDurationSeconds = 1, snapshot.Resolution, snapshot.Duration
	result.ImageCount = 0
	result.Usage = OpenAIUsage{}
	if !binding.CreatedAt.IsZero() {
		result.Duration = time.Since(binding.CreatedAt)
		if result.Duration < 0 {
			result.Duration = 0
		}
	}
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
