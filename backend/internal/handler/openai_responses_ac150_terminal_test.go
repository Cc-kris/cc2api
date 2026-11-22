package handler

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// AC150: a non-success upstream terminal must reach the Responses client once,
// without synthesizing a success event or dispatching to a second account.
func TestAC150ResponsesSingleTerminalWriter(t *testing.T) {
	for _, terminal := range []string{"response.incomplete", "response.failed"} {
		t.Run(terminal, func(t *testing.T) {
			body := ac13Created(60, "resp_ac150") + ac13Terminal(terminal, 61, "resp_ac150")
			upstream := &ac13EntryUpstream{status: http.StatusOK, bodies: []string{body}}
			rec := runAC13Entry(t, "/v1/responses", false, upstream)
			require.Equal(t, 1, upstream.calls)
			payloads := ac13Payloads(rec.Body.String())
			terminals := 0
			for _, payload := range payloads {
				switch gjson.Get(payload, "type").String() {
				case "response.completed", "response.failed", "response.incomplete":
					terminals++
				}
			}
			require.Equal(t, 1, terminals, rec.Body.String())
			last := payloads[len(payloads)-1]
			require.Equal(t, terminal, gjson.Get(last, "type").String(), rec.Body.String())
			require.Equal(t, "resp_ac150", gjson.Get(last, "response.id").String())
			requireAC13Monotonic(t, payloads, 60)
		})
	}
}

func TestAC150CompactSingleTerminalWriter(t *testing.T) {
	body := `{"error":{"code":"content_policy","type":"invalid_request_error","message":"AC150 compact synthetic rejection"}}`
	upstream := &ac13EntryUpstream{status: http.StatusBadRequest, bodies: []string{body}}
	rec := runAC13Entry(t, "/v1/responses/compact", false, upstream)
	require.Equal(t, 1, upstream.calls)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	payloads := ac13Payloads(rec.Body.String())
	require.Len(t, payloads, 1, "%s", rec.Body.String())
	require.Equal(t, "response.failed", gjson.Get(payloads[0], "type").String())
	require.Equal(t, "content_policy", gjson.Get(payloads[0], "response.error.code").String())
	require.Equal(t, "AC150 compact synthetic rejection", gjson.Get(payloads[0], "response.error.message").String())
}
