//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// V07-T12D: when every pinned account fails, the tracked variant must report
// which accounts were attempted so the handler can exclude them from the
// scheduler fallback, and each pinned account must be dialed exactly once.
func TestFetchPinnedCodexModelsManifestTrackedReportsFailedIDsOnce(t *testing.T) {
	const groupID int64 = 941
	accounts := []Account{pinnedCodexTestAccount(1), pinnedCodexTestAccount(2)}

	var mu sync.Mutex
	dialed := map[int64]int{}
	upstream := &codexModelsHTTPUpstreamStub{do: func(_ *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
		mu.Lock()
		dialed[accountID]++
		mu.Unlock()
		return &http.Response{
			StatusCode: http.StatusInternalServerError,
			Status:     "500 Internal Server Error",
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"upstream boom"}}`)),
		}, nil
	}}
	svc := newCodexModelsAPIKeyTestService(upstream)
	svc.accountRepo = codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{groupID: accounts}}
	group := &Group{
		ID:       groupID,
		Platform: PlatformOpenAI,
		CodexModelsManifestConfig: GroupCodexModelsManifestConfig{
			Enabled:    true,
			AccountIDs: []int64{1, 2},
		},
	}

	manifest, account, failedIDs, err := svc.FetchPinnedCodexModelsManifestTracked(context.Background(), group, "0.144.0")
	require.Error(t, err)
	require.Nil(t, manifest)
	require.Nil(t, account)
	require.ElementsMatch(t, []int64{1, 2}, failedIDs)

	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, map[int64]int{1: 1, 2: 1}, dialed)
}

// The untracked wrapper keeps its original contract: same error, no IDs.
func TestFetchPinnedCodexModelsManifestWrapperKeepsErrorContract(t *testing.T) {
	const groupID int64 = 942
	var mu sync.Mutex
	var calls []int64
	svc := newCodexModelsAPIKeyTestService(pinnedCodexUpstream(nil, &calls, &mu))
	svc.accountRepo = codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{groupID: {pinnedCodexTestAccount(3)}}}
	group := &Group{
		ID:       groupID,
		Platform: PlatformOpenAI,
		CodexModelsManifestConfig: GroupCodexModelsManifestConfig{
			Enabled:    true,
			AccountIDs: []int64{4},
		},
	}

	_, _, err := svc.FetchPinnedCodexModelsManifest(context.Background(), group, "0.144.0")
	require.ErrorIs(t, err, ErrNoPinnedCodexModelsAccounts)

	_, _, failedIDs, err := svc.FetchPinnedCodexModelsManifestTracked(context.Background(), group, "0.144.0")
	require.ErrorIs(t, err, ErrNoPinnedCodexModelsAccounts)
	require.Nil(t, failedIDs)

	mu.Lock()
	defer mu.Unlock()
	require.Empty(t, calls)
}
