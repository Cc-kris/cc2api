package service

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
)

const (
	GrokQuotaObservationExtraKey = "grok_quota_entitlement_observation"
	GrokBillingSnapshotExtraKey  = "grok_billing_snapshot"

	// BillingProbeSnapshotExtraKey is the upstream billing-probe snapshot that
	// becomes stale once an API-Key account's proxy actually changes (V09-AC223).
	BillingProbeSnapshotExtraKey = GrokBillingSnapshotExtraKey
)

// GrokQuotaProbeObservation is produced only by the existing state-writing
// quota service. It records a probe result, not authority to alter scheduling.
type GrokQuotaProbeObservation struct {
	StartedAt time.Time
	Active    *xai.QuotaSnapshot
	Billing   *xai.BillingSummary
}

type grokQuotaObservationRepository interface {
	RecordGrokQuotaProbeObservation(context.Context, int64, GrokQuotaProbeObservation) (bool, error)
}

type grokQuotaObservationState struct {
	ActiveStartedAt  time.Time `json:"active_started_at"`
	BillingStartedAt time.Time `json:"billing_started_at"`
	ActiveOKAt       time.Time `json:"active_ok_at"`
	DeniedAt         time.Time `json:"denied_at"`
	Denial           string    `json:"denial,omitempty"`
}

func grokQuotaObservationFromExtra(extra map[string]any) (grokQuotaObservationState, bool) {
	var state grokQuotaObservationState
	value := extra[GrokQuotaObservationExtraKey]
	if value == nil {
		return state, false
	}
	data, err := json.Marshal(value)
	if err != nil || json.Unmarshal(data, &state) != nil {
		return grokQuotaObservationState{}, false
	}
	return state, true
}

// MergeGrokQuotaProbeObservation returns the managed patch for the locked
// account row. Separate watermarks keep passive headers, failed probes, and
// billing-only probes from deleting the last successful active evidence.
func MergeGrokQuotaProbeObservation(extra map[string]any, probe GrokQuotaProbeObservation) map[string]any {
	if probe.StartedAt.IsZero() || (probe.Active == nil) == (probe.Billing == nil) {
		return nil
	}
	if probe.Active != nil && probe.Active.ObservationSource != "active_probe" || probe.Billing != nil && probe.Billing.Source != "billing_probe" {
		return nil
	}
	state, exists := grokQuotaObservationFromExtra(extra)
	quota, _ := grokQuotaSnapshotFromExtra(extra)
	if !exists {
		// The legacy comparison used second precision, so retain that meaning
		// for evidence already written before this journal existed.
		billing, _ := grokBillingSnapshotFromExtra(extra)
		if grokBillingReportsForbidden(billing) {
			if at, ok := firstGrokObservationTime(billing.UpdatedAt, billing.FetchedAt); ok {
				state.recordDenial(at, "forbidden")
			}
		}
		if quota != nil && quota.ObservationSource == "active_probe" {
			if at, ok := firstGrokObservationTime(quota.LastProbeAt, quota.UpdatedAt); ok {
				state.recordActiveResult(at, quota)
			}
		}
	}

	started := probe.StartedAt.UTC()
	patch := make(map[string]any, 2)
	if active := probe.Active; active != nil {
		if !started.After(state.ActiveStartedAt) {
			return nil
		}
		state.ActiveStartedAt = started
		state.recordActiveResult(started, active)
		// A delayed probe must not replace fresher rate-limit headers. Its
		// entitlement evidence is independent and may still be recorded.
		if at, ok := grokQuotaObservationTime(quota); !ok || !at.After(started) {
			patch[grokQuotaSnapshotExtraKey] = active
		}
	} else {
		before := state
		if grokBillingReportsForbidden(probe.Billing) {
			state.recordDenial(started, "forbidden")
		}
		if started.After(state.BillingStartedAt) {
			state.BillingStartedAt = started
			current, _ := grokBillingSnapshotFromExtra(extra)
			patch[grokBillingExtraKey] = mergeGrokBillingObservation(current, probe.Billing)
		} else if state == before {
			return nil
		}
	}
	patch[GrokQuotaObservationExtraKey] = state
	return patch
}

// Rebase a partial probe onto the billing row under the lock. Failed windows
// in the incoming response can contain data from the original, stale read.
func mergeGrokBillingObservation(current, incoming *xai.BillingSummary) *xai.BillingSummary {
	if current == nil || !incoming.Partial || len(incoming.FailedWindows) == 0 {
		return incoming
	}
	weeklyOK := !slices.Contains(incoming.FailedWindows, "weekly")
	monthlyOK := !slices.Contains(incoming.FailedWindows, "monthly")
	merged := xai.MergeBillingProbeResult(current, incoming, incoming, weeklyOK, monthlyOK)
	merged.StatusCode, merged.Source = incoming.StatusCode, incoming.Source
	merged.WeeklyStatusCode, merged.MonthlyStatusCode = incoming.WeeklyStatusCode, incoming.MonthlyStatusCode
	merged.FetchedAt, merged.UpdatedAt = incoming.FetchedAt, incoming.UpdatedAt
	if weeklyOK {
		merged.WeeklyUpdatedAt = incoming.WeeklyUpdatedAt
	}
	if monthlyOK {
		merged.MonthlyUpdatedAt = incoming.MonthlyUpdatedAt
	}
	return merged
}

func grokQuotaObservationTime(quota *xai.QuotaSnapshot) (time.Time, bool) {
	if quota == nil {
		return time.Time{}, false
	}
	return firstGrokObservationTime(quota.UpdatedAt, quota.LastProbeAt)
}

func (state *grokQuotaObservationState) recordActiveResult(at time.Time, active *xai.QuotaSnapshot) {
	if denial := grokQuotaDenial(active); denial != "" {
		state.recordDenial(at, denial)
		return
	}
	if active.StatusCode == http.StatusOK && at.After(state.ActiveOKAt) {
		state.ActiveOKAt = at
	}
}

func (state *grokQuotaObservationState) recordDenial(at time.Time, kind string) {
	if at.After(state.DeniedAt) || at.Equal(state.DeniedAt) && state.Denial == "forbidden" {
		state.DeniedAt, state.Denial = at, kind
	}
}

func grokQuotaDenial(quota *xai.QuotaSnapshot) string {
	if quota == nil {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(quota.EntitlementStatus)) {
	case "verification", "verification_required", "needs_verify", "validation":
		return "validation"
	case "banned", "violation":
		return "violation"
	case "forbidden":
		return "forbidden"
	}
	if quota.StatusCode == http.StatusForbidden {
		return "forbidden"
	}
	return ""
}

func grokBillingReportsForbidden(billing *xai.BillingSummary) bool {
	return billing != nil && (billing.StatusCode == http.StatusForbidden || billing.WeeklyStatusCode == http.StatusForbidden || billing.MonthlyStatusCode == http.StatusForbidden)
}

func (state grokQuotaObservationState) applyUsage(info *UsageInfo) {
	if state.DeniedAt.IsZero() {
		return
	}
	// Preserve second-precision comparisons used by existing provider evidence.
	if !state.ActiveOKAt.IsZero() && !state.ActiveOKAt.Truncate(time.Second).Before(state.DeniedAt.Truncate(time.Second)) {
		info.IsForbidden, info.NeedsVerify, info.IsBanned = false, false, false
		info.ForbiddenType, info.ForbiddenReason, info.ValidationURL = "", "", ""
		if info.ErrorCode == "forbidden" {
			info.ErrorCode = ""
		}
		switch strings.ToLower(strings.TrimSpace(info.GrokEntitlementStatus)) {
		case "forbidden", "verification", "verification_required", "needs_verify", "validation", "banned", "violation":
			info.GrokEntitlementStatus = ""
		}
		return
	}
	info.IsForbidden = true
	info.ForbiddenType = state.Denial
	info.NeedsVerify = state.Denial == "validation"
	info.IsBanned = state.Denial == "violation"
	info.ErrorCode = "forbidden"
}
