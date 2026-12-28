package dto

import (
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// AccountListItem is the compact admin account row returned by the lite account
// list. It omits credentials, credential status and the account group graph
// (groups, account_groups). Membership is still exposed as group_ids so the
// client can resolve names from its group list.
type AccountListItem struct {
	CNProviderQuotaSnapshot *service.CNProviderQuotaDisplay `json:"cn_provider_quota_snapshot,omitempty"`

	ID                              int64          `json:"id"`
	Name                            string         `json:"name"`
	Notes                           *string        `json:"notes"`
	Platform                        string         `json:"platform"`
	Type                            string         `json:"type"`
	OllamaCloudUsageEligible        bool                          `json:"ollama_cloud_usage_eligible"`
	OllamaCloudSessionConfigured    bool                          `json:"ollama_cloud_session_configured"`
	OpenCodeGoUsage                 *service.OpenCodeGoUsageState `json:"opencode_go_usage,omitempty"`
	Extra                           map[string]any `json:"extra"`
	ProxyID                         *int64         `json:"proxy_id"`
	Concurrency                     int            `json:"concurrency"`
	LoadFactor                      *int           `json:"load_factor,omitempty"`
	Priority                        int            `json:"priority"`
	ParentAccountID                 *int64         `json:"parent_account_id,omitempty"`
	QuotaDimension                  string         `json:"quota_dimension,omitempty"`
	RateMultiplier                  float64        `json:"rate_multiplier"`
	UpstreamCostMultiplier          *string        `json:"upstream_cost_multiplier"`
	UpstreamCostMultiplierUpdatedAt *time.Time     `json:"upstream_cost_multiplier_updated_at"`
	Status                          string         `json:"status"`
	ErrorMessage                    string         `json:"error_message"`
	LastUsedAt                      *time.Time     `json:"last_used_at"`
	ExpiresAt                       *int64         `json:"expires_at"`
	AutoPauseOnExpired              bool           `json:"auto_pause_on_expired"`
	CreatedAt                       time.Time      `json:"created_at"`
	UpdatedAt                       time.Time      `json:"updated_at"`
	Schedulable                     bool           `json:"schedulable"`
	RateLimitedAt                   *time.Time     `json:"rate_limited_at"`
	RateLimitResetAt                *time.Time     `json:"rate_limit_reset_at"`
	OverloadUntil                   *time.Time     `json:"overload_until"`
	TempUnschedulableUntil          *time.Time     `json:"temp_unschedulable_until"`
	TempUnschedulableReason         string         `json:"temp_unschedulable_reason"`
	SessionWindowStart              *time.Time     `json:"session_window_start"`
	SessionWindowEnd                *time.Time     `json:"session_window_end"`
	SessionWindowStatus             string         `json:"session_window_status"`
	WindowCostLimit                 *float64       `json:"window_cost_limit,omitempty"`
	WindowCostStickyReserve         *float64       `json:"window_cost_sticky_reserve,omitempty"`
	MaxSessions                     *int           `json:"max_sessions,omitempty"`
	SessionIdleTimeoutMin           *int           `json:"session_idle_timeout_minutes,omitempty"`
	BaseRPM                         *int           `json:"base_rpm,omitempty"`
	RPMStrategy                     *string        `json:"rpm_strategy,omitempty"`
	RPMStickyBuffer                 *int           `json:"rpm_sticky_buffer,omitempty"`
	UserMsgQueueMode                *string        `json:"user_msg_queue_mode,omitempty"`
	EnableTLSFingerprint            *bool          `json:"enable_tls_fingerprint,omitempty"`
	TLSFingerprintProfileID         *int64         `json:"tls_fingerprint_profile_id,omitempty"`
	EnableSessionIDMasking          *bool          `json:"session_id_masking_enabled,omitempty"`
	CacheTTLOverrideEnabled         *bool          `json:"cache_ttl_override_enabled,omitempty"`
	CacheTTLOverrideTarget          *string        `json:"cache_ttl_override_target,omitempty"`
	CustomBaseURLEnabled            *bool          `json:"custom_base_url_enabled,omitempty"`
	CustomBaseURL                   *string        `json:"custom_base_url,omitempty"`
	QuotaLimit                      *float64       `json:"quota_limit,omitempty"`
	QuotaUsed                       *float64       `json:"quota_used,omitempty"`
	QuotaDailyLimit                 *float64       `json:"quota_daily_limit,omitempty"`
	QuotaDailyUsed                  *float64       `json:"quota_daily_used,omitempty"`
	QuotaWeeklyLimit                *float64       `json:"quota_weekly_limit,omitempty"`
	QuotaWeeklyUsed                 *float64       `json:"quota_weekly_used,omitempty"`
	QuotaDailyResetMode             *string        `json:"quota_daily_reset_mode,omitempty"`
	QuotaDailyResetHour             *int           `json:"quota_daily_reset_hour,omitempty"`
	QuotaWeeklyResetMode            *string        `json:"quota_weekly_reset_mode,omitempty"`
	QuotaWeeklyResetDay             *int           `json:"quota_weekly_reset_day,omitempty"`
	QuotaWeeklyResetHour            *int           `json:"quota_weekly_reset_hour,omitempty"`
	QuotaResetTimezone              *string        `json:"quota_reset_timezone,omitempty"`
	QuotaDailyResetAt               *string        `json:"quota_daily_reset_at,omitempty"`
	QuotaWeeklyResetAt              *string        `json:"quota_weekly_reset_at,omitempty"`
	QuotaNotifyDailyEnabled         *bool          `json:"quota_notify_daily_enabled,omitempty"`
	QuotaNotifyDailyThreshold       *float64       `json:"quota_notify_daily_threshold,omitempty"`
	QuotaNotifyWeeklyEnabled        *bool          `json:"quota_notify_weekly_enabled,omitempty"`
	QuotaNotifyWeeklyThreshold      *float64       `json:"quota_notify_weekly_threshold,omitempty"`
	QuotaNotifyTotalEnabled         *bool          `json:"quota_notify_total_enabled,omitempty"`
	QuotaNotifyTotalThreshold       *float64       `json:"quota_notify_total_threshold,omitempty"`
	UpstreamPrepaidAmount           *float64       `json:"upstream_prepaid_amount,omitempty"`
	Proxy                           *Proxy         `json:"proxy,omitempty"`
	GroupIDs                        []int64        `json:"group_ids,omitempty"`
}

// AccountListItemFromService maps a service account to the compact list row.
func AccountListItemFromService(a *service.Account) *AccountListItem {
	if a == nil {
		return nil
	}
	full := AccountFromServiceShallow(a)
	item := &AccountListItem{
		ID:                              full.ID,
		Name:                            full.Name,
		Notes:                           full.Notes,
		Platform:                        full.Platform,
		Type:                            full.Type,
		OllamaCloudUsageEligible:        full.OllamaCloudUsageEligible,
		CNProviderQuotaSnapshot:         full.CNProviderQuotaSnapshot,
		OllamaCloudSessionConfigured:    full.OllamaCloudSessionConfigured,
		OpenCodeGoUsage:                 full.OpenCodeGoUsage,
		Extra:                           full.Extra,
		ProxyID:                         full.ProxyID,
		Concurrency:                     full.Concurrency,
		LoadFactor:                      full.LoadFactor,
		Priority:                        full.Priority,
		ParentAccountID:                 full.ParentAccountID,
		QuotaDimension:                  full.QuotaDimension,
		RateMultiplier:                  full.RateMultiplier,
		UpstreamCostMultiplier:          full.UpstreamCostMultiplier,
		UpstreamCostMultiplierUpdatedAt: full.UpstreamCostMultiplierUpdatedAt,
		Status:                          full.Status,
		ErrorMessage:                    full.ErrorMessage,
		LastUsedAt:                      full.LastUsedAt,
		ExpiresAt:                       full.ExpiresAt,
		AutoPauseOnExpired:              full.AutoPauseOnExpired,
		CreatedAt:                       full.CreatedAt,
		UpdatedAt:                       full.UpdatedAt,
		Schedulable:                     full.Schedulable,
		RateLimitedAt:                   full.RateLimitedAt,
		RateLimitResetAt:                full.RateLimitResetAt,
		OverloadUntil:                   full.OverloadUntil,
		TempUnschedulableUntil:          full.TempUnschedulableUntil,
		TempUnschedulableReason:         full.TempUnschedulableReason,
		SessionWindowStart:              full.SessionWindowStart,
		SessionWindowEnd:                full.SessionWindowEnd,
		SessionWindowStatus:             full.SessionWindowStatus,
		WindowCostLimit:                 full.WindowCostLimit,
		WindowCostStickyReserve:         full.WindowCostStickyReserve,
		MaxSessions:                     full.MaxSessions,
		SessionIdleTimeoutMin:           full.SessionIdleTimeoutMin,
		BaseRPM:                         full.BaseRPM,
		RPMStrategy:                     full.RPMStrategy,
		RPMStickyBuffer:                 full.RPMStickyBuffer,
		UserMsgQueueMode:                full.UserMsgQueueMode,
		EnableTLSFingerprint:            full.EnableTLSFingerprint,
		TLSFingerprintProfileID:         full.TLSFingerprintProfileID,
		EnableSessionIDMasking:          full.EnableSessionIDMasking,
		CacheTTLOverrideEnabled:         full.CacheTTLOverrideEnabled,
		CacheTTLOverrideTarget:          full.CacheTTLOverrideTarget,
		CustomBaseURLEnabled:            full.CustomBaseURLEnabled,
		CustomBaseURL:                   full.CustomBaseURL,
		QuotaLimit:                      full.QuotaLimit,
		QuotaUsed:                       full.QuotaUsed,
		QuotaDailyLimit:                 full.QuotaDailyLimit,
		QuotaDailyUsed:                  full.QuotaDailyUsed,
		QuotaWeeklyLimit:                full.QuotaWeeklyLimit,
		QuotaWeeklyUsed:                 full.QuotaWeeklyUsed,
		QuotaDailyResetMode:             full.QuotaDailyResetMode,
		QuotaDailyResetHour:             full.QuotaDailyResetHour,
		QuotaWeeklyResetMode:            full.QuotaWeeklyResetMode,
		QuotaWeeklyResetDay:             full.QuotaWeeklyResetDay,
		QuotaWeeklyResetHour:            full.QuotaWeeklyResetHour,
		QuotaResetTimezone:              full.QuotaResetTimezone,
		QuotaDailyResetAt:               full.QuotaDailyResetAt,
		QuotaWeeklyResetAt:              full.QuotaWeeklyResetAt,
		QuotaNotifyDailyEnabled:         full.QuotaNotifyDailyEnabled,
		QuotaNotifyDailyThreshold:       full.QuotaNotifyDailyThreshold,
		QuotaNotifyWeeklyEnabled:        full.QuotaNotifyWeeklyEnabled,
		QuotaNotifyWeeklyThreshold:      full.QuotaNotifyWeeklyThreshold,
		QuotaNotifyTotalEnabled:         full.QuotaNotifyTotalEnabled,
		QuotaNotifyTotalThreshold:       full.QuotaNotifyTotalThreshold,
		UpstreamPrepaidAmount:           full.UpstreamPrepaidAmount,
		GroupIDs:                        full.GroupIDs,
		Proxy:                           ProxyFromService(a.Proxy),
	}
	return item
}
