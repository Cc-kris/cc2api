package handler

import (
	"database/sql/driver"
	"fmt"
	"net/http"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// opsSQLCapture records the driver value bound to one INSERT placeholder and
// accepts it, so the test can assert the bound SQL arguments by position.
type opsSQLCapture struct{ dst *driver.Value }

func (c opsSQLCapture) Match(v driver.Value) bool {
	*c.dst = v
	return true
}

// TestOpsSQLAC102RecoveredChat429BindsPrimaryAttribution drives a recovered
// pre-output Chat 429 through the real opsRepository INSERT with sqlmock, so
// the bound account_id and upstream_errors come from the SQL arguments.
func TestOpsSQLAC102RecoveredChat429BindsPrimaryAttribution(t *testing.T) {
	// Real repository over sqlmock: no PostgreSQL, no network.
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })

	const insertArgs = 37
	captured := make([]driver.Value, insertArgs)
	matchers := make([]driver.Value, insertArgs)
	for i := range matchers {
		matchers[i] = opsSQLCapture{dst: &captured[i]}
	}
	mock.ExpectQuery(regexp.QuoteMeta("INSERT INTO ops_error_logs")).
		WithArgs(matchers...).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(1)))

	res := runAC102RecoveredChatFlow(t, sqlDB, "ac102-sqlmock-request")

	require.Equal(t, http.StatusOK, res.rec.Code, res.rec.Body.String())
	require.Len(t, res.upstream.requests, 2, "one pre-output account switch")
	require.True(t, StopOpsErrorLogWorkers(), "logger workers must drain before SQL assertions")
	require.NoError(t, mock.ExpectationsWereMet())

	text := func(i int) string { return fmt.Sprint(captured[i]) }
	// Column order follows insertOpsErrorLogSQL: account_id is $5, status_code $21,
	// error_message $24, error_body $25, upstream_status_code $28,
	// upstream_error_message $29, upstream_error_detail $30, upstream_errors $31.
	require.EqualValues(t, ac102FlowPrimaryID, captured[4], "bound account_id is the failed primary")
	require.Equal(t, "/v1/messages", text(9))
	require.EqualValues(t, http.StatusTooManyRequests, captured[27], "bound upstream_status_code")
	require.Contains(t, text(23), "Recovered upstream error")
	require.NotEmpty(t, text(30))
	attempts := gjson.Parse(text(30)).Array()
	require.Len(t, attempts, 1, "one failed attempt bound")
	require.EqualValues(t, ac102FlowPrimaryID, attempts[0].Get("account_id").Int())
	require.EqualValues(t, http.StatusTooManyRequests, attempts[0].Get("upstream_status_code").Int())
	require.Equal(t, "failover", attempts[0].Get("kind").String())
	for _, i := range []int{23, 24, 28, 29, 30} {
		require.NotContains(t, text(i), "routing prompt")
		require.NotContains(t, text(i), ac102FlowAPICred)
	}
}
