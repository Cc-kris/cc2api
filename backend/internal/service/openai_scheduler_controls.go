package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"golang.org/x/sync/singleflight"
)

const (
	SettingKeyOpenAIOAuthSchedulingRateMultiplier = "openai_oauth_scheduling_rate_multiplier"
	openAIOAuthSchedulingRateMultiplierSettingKey = SettingKeyOpenAIOAuthSchedulingRateMultiplier
	// defaultOpenAIOAuthSchedulingRateMultiplier 是 OAuth 参考倍率默认值；显式 0 是合法覆盖值，nil 表示回退账号自身倍率。
	defaultOpenAIOAuthSchedulingRateMultiplier = 1.0
)

// Blank overrides inherit the deployment configuration. Quota headroom remains
// YAML-only: gateway.openai_ws.scheduler_score_weights.quota_headroom.
type OpenAISchedulerSettings struct {
	StickyWeighted                 bool     `json:"openai_advanced_scheduler_sticky_weighted_enabled"`
	SubscriptionPriority           bool     `json:"openai_advanced_scheduler_subscription_priority_enabled"`
	LowUpstreamRatePriorityEnabled bool     `json:"openai_low_upstream_rate_priority_enabled"`
	OAuthSchedulingRateMultiplier  *float64 `json:"openai_oauth_scheduling_rate_multiplier"`
	LBTopK                         string   `json:"openai_advanced_scheduler_lb_top_k"`
	Priority                       string   `json:"openai_advanced_scheduler_weight_priority"`
	Load                           string   `json:"openai_advanced_scheduler_weight_load"`
	Queue                          string   `json:"openai_advanced_scheduler_weight_queue"`
	ErrorRate                      string   `json:"openai_advanced_scheduler_weight_error_rate"`
	TTFT                           string   `json:"openai_advanced_scheduler_weight_ttft"`
	Reset                          string   `json:"openai_advanced_scheduler_weight_reset"`
	PreviousResponse               string   `json:"openai_advanced_scheduler_weight_previous_response"`
	SessionSticky                  string   `json:"openai_advanced_scheduler_weight_session_sticky"`
	UpstreamCost                   string   `json:"openai_advanced_scheduler_weight_upstream_cost"`
}

type OpenAISchedulerSettingsUpdate struct {
	StickyWeighted                 *bool    `json:"openai_advanced_scheduler_sticky_weighted_enabled"`
	SubscriptionPriority           *bool    `json:"openai_advanced_scheduler_subscription_priority_enabled"`
	LowUpstreamRatePriorityEnabled *bool    `json:"openai_low_upstream_rate_priority_enabled"`
	OAuthSchedulingRateMultiplier  *float64 `json:"openai_oauth_scheduling_rate_multiplier"`
	LBTopK                         *string  `json:"openai_advanced_scheduler_lb_top_k"`
	Priority                       *string  `json:"openai_advanced_scheduler_weight_priority"`
	Load                           *string  `json:"openai_advanced_scheduler_weight_load"`
	Queue                          *string  `json:"openai_advanced_scheduler_weight_queue"`
	ErrorRate                      *string  `json:"openai_advanced_scheduler_weight_error_rate"`
	TTFT                           *string  `json:"openai_advanced_scheduler_weight_ttft"`
	Reset                          *string  `json:"openai_advanced_scheduler_weight_reset"`
	PreviousResponse               *string  `json:"openai_advanced_scheduler_weight_previous_response"`
	SessionSticky                  *string  `json:"openai_advanced_scheduler_weight_session_sticky"`
	UpstreamCost                   *string  `json:"openai_advanced_scheduler_weight_upstream_cost"`
}

func (u OpenAISchedulerSettingsUpdate) Merge(previous OpenAISchedulerSettings) OpenAISchedulerSettings {
	// Clone nullable pointer fields before json.Unmarshal so updating a numeric
	// override never mutates the caller's previous snapshot (needed for audit diff).
	if previous.OAuthSchedulingRateMultiplier != nil {
		copied := *previous.OAuthSchedulingRateMultiplier
		previous.OAuthSchedulingRateMultiplier = &copied
	}
	raw, _ := json.Marshal(u)
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	for k, v := range fields {
		if string(v) == "null" {
			delete(fields, k)
		}
	}
	raw, _ = json.Marshal(fields)
	_ = json.Unmarshal(raw, &previous)
	return previous
}

func validOAuthSchedulingRateMultiplier(n float64) bool {
	return !math.IsNaN(n) && !math.IsInf(n, 0) && n >= 0
}

func (v OpenAISchedulerSettings) settingValues() (map[string]string, error) {
	// Validate the numeric OAuth value before marshaling: json.Marshal fails on NaN/Inf.
	if v.OAuthSchedulingRateMultiplier != nil && !validOAuthSchedulingRateMultiplier(*v.OAuthSchedulingRateMultiplier) {
		return nil, infraerrors.BadRequest("INVALID_SCHEDULER_OVERRIDE", openAIOAuthSchedulingRateMultiplierSettingKey+" must be a nonnegative finite number")
	}
	raw, _ := json.Marshal(v)
	var values map[string]any
	_ = json.Unmarshal(raw, &values)
	out := make(map[string]string, len(values))
	for k, value := range values {
		if k == openAIOAuthSchedulingRateMultiplierSettingKey {
			if v.OAuthSchedulingRateMultiplier == nil {
				out[k] = ""
			} else {
				out[k] = strconv.FormatFloat(*v.OAuthSchedulingRateMultiplier, 'f', -1, 64)
			}
			continue
		}
		switch typed := value.(type) {
		case bool:
			out[k] = strconv.FormatBool(typed)
			continue
		case float64:
			out[k] = strconv.FormatFloat(typed, 'f', -1, 64)
			continue
		}
		str, _ := value.(string)
		str = strings.TrimSpace(str)
		if str != "" {
			n, err := strconv.ParseFloat(str, 64)
			invalid := err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0
			if strings.HasSuffix(k, "lb_top_k") {
				invalid = invalid || n < 1 || n > 100 || math.Trunc(n) != n
			}
			if invalid {
				return nil, infraerrors.BadRequest("INVALID_SCHEDULER_OVERRIDE", k+" must be blank or a nonnegative finite number (top K: integer 1-100)")
			}
		}
		out[k] = str
	}
	allZero := true
	for _, raw := range []string{v.Priority, v.Load, v.Queue, v.ErrorRate, v.TTFT, v.Reset} {
		if strings.TrimSpace(raw) == "" || overrideSchedulerNumber(raw, 1) > 0 {
			allZero = false
			break
		}
	}
	if allZero {
		return nil, infraerrors.BadRequest("INVALID_SCHEDULER_OVERRIDE", "base scheduler weights must not all be zero")
	}
	return out, nil
}

func parseOpenAIOAuthSchedulingRateMultiplier(values map[string]string) *float64 {
	raw, exists := values[openAIOAuthSchedulingRateMultiplierSettingKey]
	if !exists {
		// Preserve the legacy default (1.0) until an administrator explicitly clears it.
		value := defaultOpenAIOAuthSchedulingRateMultiplier
		return &value
	}
	n, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || !validOAuthSchedulingRateMultiplier(n) {
		return nil
	}
	return &n
}

func parseOpenAISchedulerSettings(values map[string]string) OpenAISchedulerSettings {
	defaults, _ := (OpenAISchedulerSettings{}).settingValues()
	raw := map[string]any{}
	for k := range defaults {
		switch {
		case k == openAIOAuthSchedulingRateMultiplierSettingKey:
			// Nullable numeric key: decoded separately to distinguish absent (1.0) vs cleared/invalid (nil).
			continue
		case strings.HasSuffix(k, "enabled"):
			raw[k] = values[k] == "true"
		default:
			raw[k] = values[k]
		}
	}
	blob, _ := json.Marshal(raw)
	var result OpenAISchedulerSettings
	_ = json.Unmarshal(blob, &result)
	result.OAuthSchedulingRateMultiplier = parseOpenAIOAuthSchedulingRateMultiplier(values)
	return result
}

// defaultOpenAISchedulerSettings returns the settings used when no stored values exist.
func defaultOpenAISchedulerSettings() OpenAISchedulerSettings {
	return OpenAISchedulerSettings{OAuthSchedulingRateMultiplier: parseOpenAIOAuthSchedulingRateMultiplier(nil)}
}

type openAISchedulerControlsCacheEntry struct {
	owner   *SettingService
	value   OpenAISchedulerSettings
	expires time.Time
}

var openAISchedulerControlsCache atomic.Pointer[openAISchedulerControlsCacheEntry]
var openAISchedulerControlsSF singleflight.Group

func (s *OpenAIGatewayService) schedulerControls(ctx context.Context) OpenAISchedulerSettings {
	if s == nil || s.rateLimitService == nil || s.rateLimitService.settingService == nil {
		return defaultOpenAISchedulerSettings()
	}
	owner := s.rateLimitService.settingService
	if c := openAISchedulerControlsCache.Load(); c != nil && c.owner == owner && time.Now().Before(c.expires) {
		return c.value
	}
	result, _, _ := openAISchedulerControlsSF.Do(fmt.Sprintf("%p", owner), func() (any, error) {
		prior := openAISchedulerControlsCache.Load()
		if prior != nil && prior.owner == owner && time.Now().Before(prior.expires) {
			return prior.value, nil
		}
		if owner.settingRepo == nil {
			return defaultOpenAISchedulerSettings(), nil
		}
		keysMap, _ := (OpenAISchedulerSettings{}).settingValues()
		keys := make([]string, 0, len(keysMap))
		for key := range keysMap {
			keys = append(keys, key)
		}
		dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		values, err := owner.settingRepo.GetMultiple(dbCtx, keys)
		readFailed := false
		if err != nil {
			slog.Warn("openai_scheduler_settings_batch_failed")
			values = map[string]string{}
			for _, key := range keys {
				if raw, getErr := owner.settingRepo.GetValue(dbCtx, key); getErr == nil {
					values[key] = raw
				} else if !errors.Is(getErr, ErrSettingNotFound) {
					readFailed = true
				}
			}
		}
		if readFailed && prior != nil && prior.owner == owner {
			openAISchedulerControlsCache.Store(&openAISchedulerControlsCacheEntry{owner: owner, value: prior.value, expires: time.Now().Add(time.Second)})
			return prior.value, nil
		}
		value := parseOpenAISchedulerSettings(values)
		ttl := 5 * time.Second
		if err != nil {
			ttl = time.Second
		}
		openAISchedulerControlsCache.Store(&openAISchedulerControlsCacheEntry{owner: owner, value: value, expires: time.Now().Add(ttl)})
		return value, nil
	})
	value, _ := result.(OpenAISchedulerSettings)
	return value
}

func overrideSchedulerNumber(raw string, fallback float64) float64 {
	n, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 {
		return fallback
	}
	return n
}

func (v OpenAISchedulerSettings) weights(base GatewayOpenAIWSSchedulerScoreWeightsView) GatewayOpenAIWSSchedulerScoreWeightsView {
	base.Priority = overrideSchedulerNumber(v.Priority, base.Priority)
	base.Load = overrideSchedulerNumber(v.Load, base.Load)
	base.Queue = overrideSchedulerNumber(v.Queue, base.Queue)
	base.ErrorRate = overrideSchedulerNumber(v.ErrorRate, base.ErrorRate)
	base.TTFT = overrideSchedulerNumber(v.TTFT, base.TTFT)
	base.Reset = overrideSchedulerNumber(v.Reset, base.Reset)
	base.UpstreamCost = overrideSchedulerNumber(v.UpstreamCost, base.UpstreamCost)
	return base
}
