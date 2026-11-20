//go:build unit

package admin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// grokJoinStaleRepo is the automatic path's view of the shared fixture. Its
// first GetByID blocks on explicit channels so the test controls where the
// stale read sits relative to the manual sync write. Its CAS result is reported
// on a channel rather than inferred from timing.
type grokJoinStaleRepo struct {
	*grokDiagCatalogRepo
	gated    bool
	readDone chan struct{}
	resume   chan struct{}
	casDone  chan bool
}

func (r *grokJoinStaleRepo) GetByID(ctx context.Context, id int64) (*service.Account, error) {
	account, err := r.grokDiagCatalogRepo.GetByID(ctx, id)
	if err != nil || r.gated {
		return account, err
	}
	r.gated = true
	close(r.readDone)
	select {
	case <-r.resume:
		return account, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (r *grokJoinStaleRepo) CompareAndSwapGrokObservedModels(ctx context.Context, id int64, expected, next json.RawMessage) (bool, error) {
	applied, err := r.grokDiagCatalogRepo.CompareAndSwapGrokObservedModels(ctx, id, expected, next)
	select {
	case r.casDone <- applied:
	default:
		// Never let additional CAS calls block the persistence path.
	}
	return applied, err
}

func TestAccountHandlerGrokModelJoinManualSyncSurvivesStaleAutomaticPersist(t *testing.T) {
	const apiKey = "join-secret"
	initial := &service.Account{
		ID: 25, Name: "grok", Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey, Status: service.StatusActive,
		Credentials: map[string]any{
			"api_key":       apiKey,
			"base_url":      "https://relay.example.com/v1",
			"model_mapping": map[string]any{"friendly": "grok-4.7"},
		},
	}
	shared := &grokDiagCatalogRepo{account: cloneGrokDiagAccount(initial)}
	scope, err := service.NewGrokCatalogScope(25, service.AccountTypeAPIKey, "https://relay.example.com/v1/models")
	require.NoError(t, err)

	// Automatic path: an observation started two hours ago, read before the manual sync.
	staleStarted := time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339Nano)
	staleObservation := service.GrokCatalogObservation{
		Models: []string{"grok-stale"},
		Attempt: service.GrokCatalogAttempt{
			StartedAt:  staleStarted,
			FinishedAt: staleStarted,
			Status:     "success",
			Scope:      scope,
		},
	}
	stale := &grokJoinStaleRepo{
		grokDiagCatalogRepo: shared,
		readDone:            make(chan struct{}),
		resume:              make(chan struct{}),
		casDone:             make(chan bool, 1),
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	persistDone := make(chan error, 1)
	go func() {
		_, persistErr := service.PersistGrokCatalogObservation(ctx, stale, 25, staleObservation)
		persistDone <- persistErr
	}()

	// Stale read is complete and the automatic attempt is parked before its CAS.
	select {
	case <-stale.readDone:
	case err := <-persistDone:
		t.Fatalf("automatic persist stopped before reading: %v", err)
	case <-ctx.Done():
		t.Fatal("automatic persist did not reach its first read")
	}

	// Manual path: the admin route syncs a newer upstream observation into the shared fixture.
	upstream := &grokDiagHandlerUpstream{responses: []*http.Response{
		{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"grok-4.7"}]}`))},
	}}
	adminSvc := &grokDiagRepoAdmin{stubAdminService: newStubAdminService(), repo: shared}
	router := newGrokDiagSyncRouter(adminSvc, shared, upstream)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/accounts/25/models/sync-upstream", nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NotContains(t, rec.Body.String(), apiKey)
	manual := grokDiagResponseObject(t, rec.Body.String())
	require.Equal(t, "fresh", manual["state"])
	require.Equal(t, []any{"grok-4.7"}, manual["models"])

	// Release the stale attempt. Its CAS expects the pre-manual snapshot, so it must be rejected.
	close(stale.resume)
	select {
	case err := <-persistDone:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal("automatic persist did not finish")
	}
	select {
	case applied := <-stale.casDone:
		require.False(t, applied, "stale CAS must not overwrite the manual snapshot")
	default:
		t.Fatal("automatic persist did not attempt a CAS")
	}

	// Final stored snapshot is the manual one; the stale observation never reached it.
	shared.mu.Lock()
	raw, err := json.Marshal(shared.account.Extra["grok_observed_models"])
	shared.mu.Unlock()
	require.NoError(t, err)
	var stored struct {
		Models      []string `json:"models"`
		FetchedAt   string   `json:"fetched_at"`
		LastAttempt struct {
			Status string `json:"status"`
		} `json:"last_attempt"`
	}
	require.NoError(t, json.Unmarshal(raw, &stored))
	require.Equal(t, []string{"grok-4.7"}, stored.Models)
	require.Equal(t, manual["fetched_at"], stored.FetchedAt)
	require.Equal(t, "success", stored.LastAttempt.Status)
	require.NotContains(t, string(raw), "grok-stale")
	require.NotContains(t, string(raw), apiKey)
}
