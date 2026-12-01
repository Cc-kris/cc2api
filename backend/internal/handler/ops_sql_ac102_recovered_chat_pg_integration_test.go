//go:build integration

package handler

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// TestOpsPGAC102RecoveredChat429PersistsAndReadsBack runs the same recovered
// Chat 429 flow as the sqlmock test, but the Ops repository writes to the
// disposable PostgreSQL fixture from openAC149BillingPostgres. The row is read
// back by its unique request ID, so repeated runs do not conflate rows.
func TestOpsPGAC102RecoveredChat429PersistsAndReadsBack(t *testing.T) {
	db := openAC149BillingPostgres(t)
	requestID := "ac102-pg-" + uuid.NewString()

	res := runAC102RecoveredChatFlow(t, db, requestID)

	require.Equal(t, http.StatusOK, res.rec.Code, res.rec.Body.String())
	require.Len(t, res.upstream.requests, 2, "one pre-output account switch")
	require.True(t, StopOpsErrorLogWorkers(), "logger workers must drain before the read-back")

	var rows int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM ops_error_logs WHERE request_id = $1`, requestID).Scan(&rows))
	require.Equal(t, 1, rows, "exactly one persisted error row for this request")

	var (
		gotAccount      int64
		gotUpstreamCode int
		gotUpstreamErrs string
		gotErrorMessage string
	)
	require.NoError(t, db.QueryRow(`
SELECT account_id, COALESCE(upstream_status_code, 0), COALESCE(upstream_errors::text, ''), COALESCE(error_message, '')
FROM ops_error_logs WHERE request_id = $1`, requestID).Scan(&gotAccount, &gotUpstreamCode, &gotUpstreamErrs, &gotErrorMessage))
	require.EqualValues(t, ac102FlowPrimaryID, gotAccount, "bound account_id is the failed primary")
	require.Equal(t, http.StatusTooManyRequests, gotUpstreamCode)
	require.Contains(t, gotErrorMessage, "Recovered upstream error")
	attempts := gjson.Parse(gotUpstreamErrs).Array()
	require.Len(t, attempts, 1, "one failed attempt persisted")
	require.EqualValues(t, ac102FlowPrimaryID, attempts[0].Get("account_id").Int())
	require.EqualValues(t, http.StatusTooManyRequests, attempts[0].Get("upstream_status_code").Int())
	require.Equal(t, "failover", attempts[0].Get("kind").String())
	for _, s := range []string{gotErrorMessage, gotUpstreamErrs} {
		require.NotContains(t, s, "routing prompt")
		require.NotContains(t, s, ac102FlowAPICred)
	}
}
