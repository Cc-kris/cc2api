package service

import (
	"bytes"
	"maps"
	"net/http"
	"slices"
	"strings"
)

func accountNeedsUpstreamBillingPayload(account *Account) bool {
	return account != nil && (account.FinanceCostMode == FinanceCostModeRequestCharge || account.FinanceProtocolConfig != nil)
}

func cloneUsageUpstreamHeaders(account *Account, headers http.Header, wsMode bool) http.Header {
	if wsMode || len(headers) == 0 {
		return nil
	}
	headerName := UpstreamRequestIDHeaderName(account)
	value := strings.TrimSpace(headers.Get(headerName))
	if value == "" {
		return nil
	}
	cloned := make(http.Header, 1)
	cloned.Set(headerName, strings.Clone(value))
	return cloned
}

// CloneForUsageRecord returns a lightweight, immutable billing snapshot of
// ForwardResult so queued async usage tasks do not retain full upstream
// response headers or unneeded billing payload buffers.
func (r *ForwardResult) CloneForUsageRecord(account *Account) *ForwardResult {
	if r == nil {
		return nil
	}
	clone := *r
	clone.UpstreamHeaders = cloneUsageUpstreamHeaders(account, r.UpstreamHeaders, false)
	if accountNeedsUpstreamBillingPayload(account) {
		clone.UpstreamBillingPayload = bytes.Clone(r.UpstreamBillingPayload)
	} else {
		clone.UpstreamBillingPayload = nil
	}
	clone.ImageOutputSizes = slices.Clone(r.ImageOutputSizes)
	clone.ImageSizeBreakdown = maps.Clone(r.ImageSizeBreakdown)
	return &clone
}

// CloneForUsageRecord returns a lightweight, immutable billing snapshot of
// OpenAIForwardResult so queued async usage tasks do not retain media response
// bodies, full response headers, WebSocket replay items, or unneeded billing
// payload buffers.
func (r *OpenAIForwardResult) CloneForUsageRecord(account *Account) *OpenAIForwardResult {
	if r == nil {
		return nil
	}
	clone := *r
	clone.GrokMediaResponseBody = nil
	clone.ResponseHeaders = nil
	clone.wsReplayInput = nil
	clone.wsReplayInputExists = false
	clone.UpstreamHeaders = cloneUsageUpstreamHeaders(account, r.UpstreamHeaders, r.OpenAIWSMode)
	if accountNeedsUpstreamBillingPayload(account) {
		clone.UpstreamBillingPayload = bytes.Clone(r.UpstreamBillingPayload)
	} else {
		clone.UpstreamBillingPayload = nil
	}
	clone.ImageOutputSizes = slices.Clone(r.ImageOutputSizes)
	clone.ImageSizeBreakdown = maps.Clone(r.ImageSizeBreakdown)
	if r.AudioUsage != nil {
		audioCopy := *r.AudioUsage
		clone.AudioUsage = &audioCopy
	}
	clone.AuxiliaryUsages = slices.Clone(r.AuxiliaryUsages)
	return &clone
}
