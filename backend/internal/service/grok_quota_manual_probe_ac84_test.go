//go:build unit

package service

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// grokManualProbeDeadlineUpstream records the deadline the manual probe gives
// its /v1/responses request and otherwise delegates to the hybrid fixture.
type grokManualProbeDeadlineUpstream struct {
	grokHybridUpstream
	mu                   sync.Mutex
	responsesDeadline    time.Duration
	responsesDeadlineSet bool
}

func (u *grokManualProbeDeadlineUpstream) Do(req *http.Request, proxyURL string, accountID int64, concurrency int) (*http.Response, error) {
	if req.URL.Path == "/v1/responses" {
		if deadline, ok := req.Context().Deadline(); ok {
			u.mu.Lock()
			u.responsesDeadline = time.Until(deadline)
			u.responsesDeadlineSet = true
			u.mu.Unlock()
		}
	}
	return u.grokHybridUpstream.Do(req, proxyURL, accountID, concurrency)
}

func (u *grokManualProbeDeadlineUpstream) deadline() (time.Duration, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.responsesDeadline, u.responsesDeadlineSet
}

// V06-AC84 / V06-R14: the manual Responses probe must send the fixed
// synth body input ".", max_output_tokens 1 and store false, a model that
// account mapping cannot rewrite, and a 20s upstream deadline.
func TestGrokQuotaManualProbeAC84SynthesizedResponsesShape(t *testing.T) {
	t.Parallel()

	account := healthyGrokQuotaOAuthAccount(841)
	account.Credentials["model_mapping"] = map[string]any{
		"grok":          "grok-composer",
		"grok-composer": "grok-composer-2.5-fast",
	}
	repo := &grokQuotaAccountRepo{mockAccountRepoForPlatform: &mockAccountRepoForPlatform{
		accountsByID: map[int64]*Account{account.ID: account},
	}}
	upstream := &grokManualProbeDeadlineUpstream{}
	svc := NewGrokQuotaService(repo, nil, NewGrokTokenProvider(repo, nil), upstream, nil)

	result, err := svc.QueryQuotaReadOnly(context.Background(), account.ID)
	require.NoError(t, err)
	require.NotNil(t, result)

	requests, bodies := upstream.snapshot()
	var probeBody []byte
	probeCalls := 0
	for i, req := range requests {
		if req.URL.Path != "/v1/responses" {
			require.Equal(t, http.MethodGet, req.Method)
			continue
		}
		probeCalls++
		require.Equal(t, http.MethodPost, req.Method)
		probeBody = bodies[i]
	}
	require.Equal(t, 1, probeCalls, "manual probe must issue exactly one Responses request")
	require.NotEmpty(t, probeBody)

	require.Equal(t, grokDefaultResponsesModel, gjson.GetBytes(probeBody, "model").String())
	require.NotContains(t, string(probeBody), "grok-composer")
	require.Equal(t, ".", gjson.GetBytes(probeBody, "input").String())
	require.EqualValues(t, 1, gjson.GetBytes(probeBody, "max_output_tokens").Int())
	require.True(t, gjson.GetBytes(probeBody, "max_output_tokens").Exists())
	require.True(t, gjson.GetBytes(probeBody, "store").Exists())
	require.False(t, gjson.GetBytes(probeBody, "store").Bool())
	require.False(t, gjson.GetBytes(probeBody, "stream").Bool())

	require.Equal(t, grokDefaultResponsesModel, result.Model)
	require.False(t, result.Persisted)
	require.Zero(t, repo.updateCalls)
	require.Zero(t, repo.rateLimitedCalls)
	require.Zero(t, repo.tempUnschedCalls)

	deadline, ok := upstream.deadline()
	require.True(t, ok, "manual probe must carry an upstream deadline")
	require.LessOrEqual(t, deadline, 20*time.Second)
	require.Greater(t, deadline, 19*time.Second)
}
