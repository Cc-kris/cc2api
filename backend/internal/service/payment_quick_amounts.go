package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/shopspring/decimal"
)

const maxQuickAmounts = 20

// defaultQuickAmounts returns a fresh copy of the default balance recharge quick amounts.
func defaultQuickAmounts() []float64 {
	return []float64{10, 50, 100, 500}
}

func quickAmountValueValid(v float64) bool {
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return false
	}
	d := decimal.NewFromFloat(v)
	return d.IsPositive() && d.Equal(d.Round(2))
}

// NormalizeQuickAmounts validates and normalizes quick recharge amounts on the write path:
// enforces <= 20 items, every item > 0 finite with <= 2 decimal places, deduplicated and sorted ascending.
func NormalizeQuickAmounts(raw []float64) ([]float64, error) {
	if len(raw) > maxQuickAmounts {
		return nil, fmt.Errorf("quick amounts exceed limit of %d", maxQuickAmounts)
	}
	if len(raw) == 0 {
		return []float64{}, nil
	}
	out := make([]float64, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, v := range raw {
		if !quickAmountValueValid(v) {
			return nil, fmt.Errorf("quick amounts must be positive finite numbers with at most 2 decimal places")
		}
		d := decimal.NewFromFloat(v).Round(2)
		key := d.StringFixed(2)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, d.InexactFloat64())
	}
	sort.Float64s(out)
	return out, nil
}

// encodeQuickAmounts marshals normalized quick amounts to JSON.
// Explicit empty slices are persisted as "[]" so read path distinguishes them from unset "".
func encodeQuickAmounts(amounts []float64) (string, error) {
	if amounts == nil {
		amounts = []float64{}
	}
	raw, err := json.Marshal(amounts)
	if err != nil {
		return "", fmt.Errorf("marshal quick amounts: %w", err)
	}
	return string(raw), nil
}

// parseQuickAmounts parses stored PAYMENT_QUICK_AMOUNTS on the read path.
// Unset/empty/invalid JSON falls back to defaultQuickAmounts ([10,50,100,500]).
// Explicit "[]" returns an empty non-nil slice [].
func parseQuickAmounts(raw string) []float64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return defaultQuickAmounts()
	}
	var items []float64
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		slog.Warn("[Payment] parseQuickAmounts: unmarshal failed", "error", err)
		return defaultQuickAmounts()
	}
	if items == nil {
		return defaultQuickAmounts()
	}
	if len(items) == 0 {
		return []float64{}
	}
	out := make([]float64, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, v := range items {
		if !quickAmountValueValid(v) {
			continue
		}
		d := decimal.NewFromFloat(v).Round(2)
		key := d.StringFixed(2)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, d.InexactFloat64())
	}
	if len(out) == 0 {
		return defaultQuickAmounts()
	}
	sort.Float64s(out)
	return out
}

// resolveQuickAmountsUpdate validates QuickAmounts and CustomAmountEnabled together
// (loading stored peer setting when only one field is provided).
// Rejects disabling custom amount while effective quick amounts is empty.
func (s *PaymentConfigService) resolveQuickAmountsUpdate(ctx context.Context, req UpdatePaymentConfigRequest) (string, error) {
	if req.QuickAmounts == nil && req.CustomAmountEnabled == nil {
		return "", nil
	}
	stored := map[string]string{}
	if (req.QuickAmounts == nil || req.CustomAmountEnabled == nil) && s != nil && s.settingRepo != nil {
		var err error
		stored, err = s.settingRepo.GetMultiple(ctx, []string{SettingQuickAmounts, SettingCustomAmountEnabled})
		if err != nil {
			return "", fmt.Errorf("get quick amount settings: %w", err)
		}
	}

	var effectiveAmounts []float64
	if req.QuickAmounts != nil {
		var err error
		effectiveAmounts, err = NormalizeQuickAmounts(*req.QuickAmounts)
		if err != nil {
			return "", infraerrors.BadRequest("INVALID_QUICK_AMOUNTS", err.Error())
		}
	} else {
		effectiveAmounts = parseQuickAmounts(stored[SettingQuickAmounts])
	}

	effectiveCustomEnabled := stored[SettingCustomAmountEnabled] == "true"
	if req.CustomAmountEnabled != nil {
		effectiveCustomEnabled = *req.CustomAmountEnabled
	}

	if !effectiveCustomEnabled && len(effectiveAmounts) == 0 {
		return "", infraerrors.BadRequest("INVALID_QUICK_AMOUNTS", "at least one quick amount is required when custom amount is disabled")
	}

	if req.QuickAmounts == nil {
		return "", nil
	}
	return encodeQuickAmounts(effectiveAmounts)
}

// matchesQuickAmount checks whether amount exactly matches one of quickAmounts at cent (2 decimal) precision.
func matchesQuickAmount(amount float64, quickAmounts []float64) bool {
	if !quickAmountValueValid(amount) {
		return false
	}
	target := decimal.NewFromFloat(amount)
	for _, q := range quickAmounts {
		if !quickAmountValueValid(q) {
			continue
		}
		if target.Equal(decimal.NewFromFloat(q)) {
			return true
		}
	}
	return false
}
