package routes

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Content-policy rejection on the Chat route. The upstream terminal is a
// response.failed with code moderation_blocked. Another account would reject the
// same content, so the gateway must not dispatch the backup. The client gets a
// specific, Chat-compatible error instead of a generic 502.

const ac150ChatContentRejected = `{"type":"response.failed","sequence_number":4,"response":{"id":"resp_ac150_chat_routes","object":"response","created_at":1794848626,"model":"gpt-5.5","status":"failed","output":[],"error":{"code":"moderation_blocked","type":"invalid_request_error","param":"input","message":"Synthetic content rejection."}}}`

// ac150ChatCancelingUpstream cancels the client context on the first dispatch,
// then answers with the scripted in-memory body. No socket is opened.
type ac150ChatCancelingUpstream struct {
	service.HTTPUpstream
	cancel context.CancelFunc
}

func (u ac150ChatCancelingUpstream) Do(req *http.Request, proxy string, accountID int64, concurrency int) (*http.Response, error) {
	u.cancel()
	return u.HTTPUpstream.Do(req, proxy, accountID, concurrency)
}

func serveAC150ChatRouteWithContext(ctx context.Context, router *gin.Engine, stream bool) *httptest.ResponseRecorder {
	body := fmt.Sprintf(`{"model":"gpt-5.5","stream":%t,"messages":[{"role":"user","content":"AC150 chat routes synthetic"}]}`, stream)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// Stream, pre-output: the rejection arrives before any byte is written. The
// backup must not be dispatched, and the client gets one JSON error with the
// specific upstream code and a 400 status.
func TestAC150ChatRoutesStreamPreOutputContentRejectionNoBackup(t *testing.T) {
	const primaryID, backupID = int64(9771), int64(9772)
	router, upstream := newAC150ChatRouter(t, primaryID, backupID, map[int64][]string{
		primaryID: {ac150ChatFrame(ac150ChatCreated) + ac150ChatFrame(ac150ChatContentRejected)},
		backupID:  {ac150ChatFrame(ac150ChatCreated) + ac150ChatFrame(ac150ChatDelta) + ac150ChatFrame(ac150ChatCompleted)},
	})
	rec := serveAC150ChatRoute(t, router, true)

	ids, _ := upstream.dispatches()
	require.Equal(t, []int64{primaryID}, ids, "content rejection is not replayed on another account")
	wire := rec.Body.String()
	require.Equal(t, http.StatusBadRequest, rec.Code, wire)
	require.Contains(t, rec.Header().Get("Content-Type"), "application/json")
	require.True(t, gjson.Valid(wire), wire)
	require.Equal(t, "moderation_blocked", gjson.Get(wire, "error.code").String(), wire)
	require.Equal(t, "Synthetic content rejection.", gjson.Get(wire, "error.message").String(), wire)
	require.False(t, gjson.Get(wire, "choices").Exists(), "no success body: %s", wire)
	require.NotContains(t, wire, "data: [DONE]")
	require.NotContains(t, wire, "response.failed")
}

// Buffered: nothing is written before the terminal, so the rejection is a plain
// JSON 400 with the same specific error and no backup dispatch.
func TestAC150ChatRoutesBufferedPreOutputContentRejectionNoBackup(t *testing.T) {
	const primaryID, backupID = int64(9781), int64(9782)
	router, upstream := newAC150ChatRouter(t, primaryID, backupID, map[int64][]string{
		primaryID: {ac150ChatFrame(ac150ChatCreated) + ac150ChatFrame(ac150ChatContentRejected)},
		backupID:  {ac150ChatFrame(ac150ChatCreated) + ac150ChatFrame(ac150ChatDelta) + ac150ChatFrame(ac150ChatCompleted)},
	})
	rec := serveAC150ChatRoute(t, router, false)

	ids, _ := upstream.dispatches()
	require.Equal(t, []int64{primaryID}, ids, "content rejection is not replayed on another account")
	wire := rec.Body.String()
	require.Equal(t, http.StatusBadRequest, rec.Code, wire)
	require.True(t, gjson.Valid(wire), wire)
	require.Equal(t, "moderation_blocked", gjson.Get(wire, "error.code").String(), wire)
	require.Equal(t, "Synthetic content rejection.", gjson.Get(wire, "error.message").String(), wire)
	require.False(t, gjson.Get(wire, "choices").Exists(), "no success body: %s", wire)
	require.NotContains(t, wire, "response.failed")
}

// Stream, post-output: the delta is already visible, so the status stays 200.
// The client gets exactly one Chat error frame as the last frame, with no
// finish, no [DONE], and no backup dispatch.
func TestAC150ChatRoutesStreamPostOutputContentRejectionSingleErrorFrame(t *testing.T) {
	const primaryID, backupID = int64(9791), int64(9792)
	router, upstream := newAC150ChatRouter(t, primaryID, backupID, map[int64][]string{
		primaryID: {ac150ChatFrame(ac150ChatCreated) + ac150ChatFrame(ac150ChatDelta) + ac150ChatFrame(ac150ChatContentRejected) + ac150ChatFrame(ac150ChatCompleted)},
		backupID:  {ac150ChatFrame(ac150ChatCreated) + ac150ChatFrame(ac150ChatDelta) + ac150ChatFrame(ac150ChatCompleted)},
	})
	rec := serveAC150ChatRoute(t, router, true)

	ids, _ := upstream.dispatches()
	require.Equal(t, []int64{primaryID}, ids, "committed output is never replayed on the backup")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	wire := rec.Body.String()
	require.Contains(t, rec.Header().Get("Content-Type"), "text/event-stream")
	payloads, errorFrames, finishFrames, content := ac150ChatStreamFrames(t, wire)
	require.Equal(t, 1, errorFrames, wire)
	require.Zero(t, finishFrames, "no successful finish after a rejected terminal")
	require.Equal(t, "Visible partial text.", content, "delta appears once")
	require.NotContains(t, wire, "data: [DONE]")
	require.NotContains(t, wire, "response.failed")
	require.NotContains(t, wire, "response.completed")
	require.NotEmpty(t, payloads)
	last := payloads[len(payloads)-1]
	require.Equal(t, "moderation_blocked", gjson.Get(last, "error.code").String(), last)
	require.Equal(t, "Synthetic content rejection.", gjson.Get(last, "error.message").String(), last)
}

func TestAC150ChatRoutesContentRejectionRedactsSensitiveQuery(t *testing.T) {
	const primaryID, backupID = int64(9811), int64(9812)
	const marker = "synthetic-query-value"
	failed := strings.Replace(ac150ChatContentRejected, "Synthetic content rejection.",
		"Synthetic content rejection. https://fixture.invalid/details?access_token="+marker, 1)
	router, upstream := newAC150ChatRouter(t, primaryID, backupID, map[int64][]string{
		primaryID: {ac150ChatFrame(ac150ChatCreated) + ac150ChatFrame(failed)},
	})
	rec := serveAC150ChatRoute(t, router, false)

	ids, _ := upstream.dispatches()
	require.Equal(t, []int64{primaryID}, ids)
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	require.NotContains(t, rec.Body.String(), marker)
	require.JSONEq(t, `{"error":{"type":"invalid_request_error","code":"moderation_blocked","param":"input","message":"Synthetic content rejection. https://fixture.invalid/details?access_token=***"}}`, rec.Body.String())
}

// Canceled client: the first dispatch cancels the request context, then the
// primary returns an ordinary pre-output failed terminal. A canceled client has
// nobody to answer, so the gateway must not switch to the backup.
func TestAC150ChatRoutesCanceledClientDoesNotFailOver(t *testing.T) {
	const primaryID, backupID = int64(9801), int64(9802)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	scripted := &ac150ChatScriptedUpstream{scripts: map[int64][]string{
		primaryID: {ac150ChatFrame(ac150ChatCreated) + ac150ChatFrame(ac150ChatFailed)},
		backupID:  {ac150ChatFrame(ac150ChatCreated) + ac150ChatFrame(ac150ChatDelta) + ac150ChatFrame(ac150ChatCompleted)},
	}}
	router := newAC150ChatRouterWithUpstream(t, primaryID, backupID, ac150ChatCancelingUpstream{HTTPUpstream: scripted, cancel: cancel})
	rec := serveAC150ChatRouteWithContext(ctx, router, true)

	ids, _ := scripted.dispatches()
	require.Equal(t, []int64{primaryID}, ids, "a canceled client must not cause a replay on the backup")
	wire := rec.Body.String()
	require.NotContains(t, wire, "Visible partial text.", "backup output must not reach the client")
	require.NotContains(t, wire, "data: [DONE]")
	require.NotContains(t, wire, `"finish_reason":"stop"`)
	require.NotContains(t, wire, "response.failed")
}
