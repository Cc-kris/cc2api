package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// AC83 names the sync path itself for the bare /data/models array. The parser is
// covered unit-by-unit elsewhere; this drives the array body through
// SyncUpstreamModelCatalog and checks the persisted snapshot keeps the same
// redacted scope and fingerprint.
func TestGrokCatalogAC83SyncBareArrayWritesScopedSnapshot(t *testing.T) {
	const base = "https://catalog-ac83.invalid/v1"
	account := grokOAuthModelSyncTestAccount(base)
	repo := newGrokCatalogMemoryRepo(account)
	upstream := grokCatalogSequencedUpstream(func(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.String() != base+"/models" {
			return nil, errors.New("unexpected catalog fixture request")
		}
		body := `["grok-4.7",{"id":"grok-4.6"},"grok-4.7",{"model":"models/grok-4.5"}]`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	svc := &AccountTestService{cfg: upstreamModelSyncTestConfig(), httpUpstream: upstream, accountRepo: repo,
		grokTokenProvider: NewGrokTokenProvider(nil, nil)}

	view, err := repo.GetByID(context.Background(), account.ID)
	require.NoError(t, err)
	catalog, err := svc.SyncUpstreamModelCatalog(context.Background(), view)
	require.NoError(t, err)
	require.Equal(t, []string{"grok-4.5", "grok-4.6", "grok-4.7"}, catalog.Models)
	require.Equal(t, "upstream", catalog.DiscoverySource)

	stored, err := repo.GetByID(context.Background(), account.ID)
	require.NoError(t, err)
	snap := parseGrokObservedModels(stored.Extra)
	require.NotNil(t, snap)
	require.Equal(t, catalog.Models, snap.Models)
	require.Equal(t, "upstream_v1_models", snap.Source)
	require.NotEmpty(t, snap.FetchedAt)
	require.Equal(t, snap.SuccessStartedAt, snap.LastAttempt.StartedAt)
	require.Equal(t, grokCatalogStatusSuccess, snap.LastAttempt.Status)
	require.NotNil(t, snap.Scope)
	require.Equal(t, int64(account.ID), snap.Scope.AccountID)
	require.Equal(t, AccountTypeOAuth, snap.Scope.AccountType)

	wantScope, err := NewGrokCatalogScope(account.ID, AccountTypeOAuth, base+"/models")
	require.NoError(t, err)
	require.Equal(t, wantScope.Endpoint, snap.Scope.Endpoint)
	require.Equal(t, wantScope.Fingerprint, snap.Scope.Fingerprint)
	require.NotContains(t, snap.Scope.Endpoint, "oauth-access-token")
	require.NotContains(t, snap.Scope.Fingerprint, "oauth-access-token")
}

// A duplicate success observation must not reach the compare-and-swap at all,
// and must leave both the returned and the stored snapshot byte-for-byte equal
// in parsed form.
func TestGrokCatalogAC83PersistDuplicateSuccessIsIdempotent(t *testing.T) {
	const accountID = 25
	ctx := context.Background()
	repo := newGrokCatalogMemoryRepo(&Account{ID: accountID, Platform: PlatformGrok})
	scope, err := NewGrokCatalogScope(accountID, AccountTypeAPIKey, "https://catalog-ac83.invalid/v1/models")
	require.NoError(t, err)
	observation := grokCatalogPersistSuccess(scope, "2026-10-25T02:00:00Z", "2026-10-25T02:00:01Z", "grok-4.7")

	first, err := PersistGrokCatalogObservation(ctx, repo, accountID, observation)
	require.NoError(t, err)
	require.Equal(t, 1, repo.casCalls)
	require.Zero(t, repo.updateExtraCalls)
	require.Equal(t, []string{"grok-4.7"}, first.Models)

	writesBefore := repo.casCalls
	second, err := PersistGrokCatalogObservation(ctx, repo, accountID, observation)
	require.NoError(t, err)
	require.Zero(t, repo.casCalls-writesBefore)
	require.Equal(t, first, second)

	stored, err := repo.GetByID(ctx, accountID)
	require.NoError(t, err)
	require.Equal(t, first, parseGrokObservedModels(stored.Extra))
	require.Zero(t, repo.updateExtraCalls)
}

// Strict rejection must extend to the highest-priority object field: a
// non-string model/id, trailing bytes after a valid array, and a bare object
// entry hidden inside a valid-looking list are all invalid responses, and no
// error text may echo the body.
func TestGrokCatalogAC83ParserRejectsRemainingIllegalShapes(t *testing.T) {
	cases := []string{
		`{"data":[{"model":123}]}`,
		`{"data":[{"id":true,"model":"grok-4.7"}]}`,
		`["grok-4.7"]{}`,
		`["grok-4.7",]`,
		`{"data":[{"model":"grok-4.7"},{"id":{"nested":"nope"}}]}`,
	}
	for _, body := range cases {
		for _, parse := range []func([]byte) ([]string, error){
			parseGrokCatalogModelIDs,
			extractGrokUpstreamModelIDs,
		} {
			ids, err := parse([]byte(body))
			require.Error(t, err, "body %q must be rejected", body)
			require.Empty(t, ids)
			require.NotContains(t, err.Error(), "nested")
			require.NotContains(t, err.Error(), "nope")
		}
	}
}
