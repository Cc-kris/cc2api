package service

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// duplicateAccountMaxNameRunes matches the accounts.name column limit (MaxLen(100)).
const duplicateAccountMaxNameRunes = 100

// duplicateAccountFingerprint records the request shape of an account copy.
// The source ID is the only request input, so it forms the whole fingerprint.
func duplicateAccountFingerprint(sourceID int64) string {
	digest := sha256.Sum256([]byte("admin.accounts.duplicate\x00" + strconv.FormatInt(sourceID, 10)))
	return hex.EncodeToString(digest[:])
}

// duplicateAccountName returns the source name with " (Copy)" appended. The
// source name is truncated so the result fits maxAccountNameRunes.
func duplicateAccountName(sourceName string) string {
	suffix := " (Copy)"
	baseRunes := []rune(strings.TrimSpace(sourceName))
	maxBaseRunes := duplicateAccountMaxNameRunes - len([]rune(suffix))
	if len(baseRunes) > maxBaseRunes {
		baseRunes = baseRunes[:maxBaseRunes]
	}
	return string(baseRunes) + suffix
}

func cloneAccountValuePointer[T any](value *T) *T {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

// cloneAccountJSONMap deep-copies a JSON-shaped map so the copy shares no nested
// maps or slices with the source account.
func cloneAccountJSONMap(value map[string]any) (map[string]any, error) {
	if value == nil {
		return nil, nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var cloned map[string]any
	if err := json.Unmarshal(raw, &cloned); err != nil {
		return nil, err
	}
	return cloned, nil
}

// cloneAccountForDuplicate builds the unsaved copy of source. The copy is
// inactive and unschedulable. Runtime state, group bindings, parent links,
// observed quota snapshots, and the Codex fingerprint seed are not copied.
// now is the effective time of the copied upstream cost multiplier.
func cloneAccountForDuplicate(source *Account, now time.Time) (*Account, error) {
	credentials, err := cloneAccountJSONMap(source.Credentials)
	if err != nil {
		return nil, err
	}
	extra, err := cloneAccountJSONMap(source.Extra)
	if err != nil {
		return nil, err
	}
	// The seed identifies one account's client fingerprint. The copy gets a new
	// seed when its fingerprint is first initialized.
	delete(extra, "codex_fingerprint_seed")

	cloned := &Account{
		Name:               duplicateAccountName(source.Name),
		Notes:              cloneAccountValuePointer(source.Notes),
		Platform:           source.Platform,
		Type:               source.Type,
		Credentials:        credentials,
		Extra:              extra,
		ProxyID:            cloneInt64Pointer(source.ProxyID),
		Concurrency:        source.Concurrency,
		Priority:           source.Priority,
		RateMultiplier:     cloneAccountValuePointer(source.RateMultiplier),
		LoadFactor:         cloneAccountValuePointer(source.LoadFactor),
		Status:             StatusDisabled,
		Schedulable:        false,
		ExpiresAt:          cloneAccountValuePointer(source.ExpiresAt),
		AutoPauseOnExpired: source.AutoPauseOnExpired,
		QuotaDimension:     source.QuotaDimension,
	}
	if source.UpstreamCostMultiplier != nil {
		cloned.UpstreamCostMultiplier = cloneAccountValuePointer(source.UpstreamCostMultiplier)
		effectiveAt := now
		cloned.UpstreamCostMultiplierUpdatedAt = &effectiveAt
	}
	return cloned, nil
}
