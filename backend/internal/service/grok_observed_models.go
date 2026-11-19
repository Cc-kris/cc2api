package service

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

const grokObservedModelsExtraKey = "grok_observed_models"
const grokObservedModelsTTL = 6 * time.Hour

func parseGrokObservedModels(extra map[string]any) *GrokObservedModelsSnapshot {
	if extra == nil {
		return nil
	}
	raw, ok := extra[grokObservedModelsExtraKey]
	if !ok || raw == nil {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var snap GrokObservedModelsSnapshot
	if err := json.Unmarshal(b, &snap); err != nil {
		return nil
	}
	if len(snap.Models) == 0 && snap.LastAttempt == nil {
		return nil
	}
	return &snap
}

func buildGrokCatalogObservation(account *Account, req *http.Request, started time.Time, models []string, cause error) GrokCatalogObservation {
	finished := time.Now().UTC()
	if !started.IsZero() && finished.Before(started) {
		finished = started
	}
	if started.IsZero() {
		started = finished
	}
	attempt := GrokCatalogAttempt{
		StartedAt:  started.UTC().Format(time.RFC3339Nano),
		FinishedAt: finished.UTC().Format(time.RFC3339Nano),
		Scope:      grokCatalogScopeFromRequest(account, req),
	}
	if cause == nil {
		attempt.Status = grokCatalogStatusSuccess
		return GrokCatalogObservation{Models: append([]string(nil), models...), Attempt: attempt}
	}
	attempt.Status = grokCatalogStatusFailed
	attempt.ErrorCode = grokCatalogErrorCode(cause)
	return GrokCatalogObservation{Attempt: attempt}
}

func grokCatalogScopeFromRequest(account *Account, req *http.Request) *GrokCatalogScope {
	if account == nil || req == nil || req.URL == nil {
		return nil
	}
	scope, err := NewGrokCatalogScope(account.ID, account.Type, req.URL.String())
	if err != nil {
		return nil
	}
	return scope
}

func grokCatalogErrorCode(err error) string {
	if errors.Is(err, errGrokCatalogEmpty) {
		return "empty_catalog"
	}
	var syncErr *UpstreamModelSyncError
	if !errors.As(err, &syncErr) {
		return "transport"
	}
	switch syncErr.Kind {
	case UpstreamModelSyncErrorConfiguration, UpstreamModelSyncErrorUnsupported:
		return "configuration"
	case UpstreamModelSyncErrorInternal:
		return "persistence"
	}
	switch {
	case strings.Contains(syncErr.Message, "too large"):
		return "too_large"
	case strings.Contains(syncErr.Message, "no supported models"):
		return "empty_catalog"
	case strings.Contains(syncErr.Message, "not valid JSON"):
		return "invalid_response"
	case syncErr.StatusCode != 0:
		return "http_error"
	default:
		return "transport"
	}
}

func grokObservedSnapshotFresh(snap *GrokObservedModelsSnapshot, scope *GrokCatalogScope, now time.Time) bool {
	if snap == nil || scope == nil || strings.TrimSpace(scope.Fingerprint) == "" || !grokCatalogHasModelID(snap.Models) {
		return false
	}
	if snap.Scope == nil || snap.Scope.Fingerprint != scope.Fingerprint {
		return false
	}
	fetched, ok := parseGrokCatalogTimestamp(snap.FetchedAt)
	if !ok || fetched.After(now) {
		return false
	}
	return now.Sub(fetched) < grokObservedModelsTTL
}

func parseGrokCatalogTimestamp(value string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		parsed, err := time.Parse(layout, strings.TrimSpace(value))
		if err == nil {
			return parsed, true
		}
	}
	return time.Time{}, false
}
