package routes

import (
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// ac150NonJSONOAuthAccount builds a synthetic static OpenAI OAuth account with
// the OpenAI passthrough mode enabled. Credentials are placeholders only; no
// token exchange, refresh, or login runs, and every dispatch goes through the
// in-process ac150NonJSONUpstream fake. The base_url uses the reserved .invalid
// TLD so any request that escaped the fake would fail to resolve.
func ac150NonJSONOAuthAccount(id int64, priority int) service.Account {
	return service.Account{
		ID: id, Name: "ac150-oauth-acct", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
		Status: service.StatusActive, Schedulable: true, Priority: priority,
		Credentials: map[string]any{"access_token": "synthetic-oauth-access", "base_url": "https://ac150-oauth.invalid"},
		Extra:       map[string]any{"openai_passthrough": true},
	}
}

// TestAC150RoutesResponsesOAuthPassthroughNonJSON2xxFailsOverToBackup drives
// /v1/responses through the registered routes and the real OpenAI passthrough
// handler with an OAuth primary. The primary returns HTTP 200 text/plain, so the
// gateway must dispatch once to the OAuth backup and write only its valid JSON.
func TestAC150RoutesResponsesOAuthPassthroughNonJSON2xxFailsOverToBackup(t *testing.T) {
	const primaryID, backupID = int64(9941), int64(9942)
	upstream := &ac150NonJSONUpstream{
		bodies: map[int64]string{primaryID: ac150NonJSONRaw, backupID: ac150NonJSONOK},
		types:  map[int64]string{primaryID: "text/plain", backupID: "application/json"},
	}
	var counter *ac150CountingWriter
	router := newAC150NonJSONRouter(t, service.PlatformOpenAI, ac150NonJSONOAuthAccount(primaryID, 0), ac150NonJSONOAuthAccount(backupID, 1), upstream, &counter)

	rec := serveAC150NonJSON(router, "/v1/responses", `{"model":"gpt-5.4","stream":false,"input":"AC150 routes oauth synthetic"}`)

	ids, paths := upstream.dispatches()
	require.Equal(t, []int64{primaryID, backupID}, ids, "primary OAuth non-JSON 2xx must dispatch exactly once to OAuth backup")
	// OAuth accounts dispatch to the ChatGPT Codex backend path, not /v1/responses.
	require.Equal(t, []string{"/backend-api/codex/responses", "/backend-api/codex/responses"}, paths)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "resp_ac150_nonjson_ok", gjson.Get(rec.Body.String(), "id").String())
	require.NotContains(t, rec.Body.String(), ac150NonJSONRaw)
	require.True(t, gjson.Valid(rec.Body.String()), "client must receive one valid JSON body")
	require.NotNil(t, counter)
	require.Equal(t, 1, counter.bodyWrites, "OAuth success must write exactly one body")
}

// TestAC150RoutesResponsesOAuthPassthroughNonJSON2xxExhaustionSingleTerminal
// makes both OAuth accounts return HTTP 200 text/plain. The client must get one
// terminal error body, the raw text must not leak, and dispatch must stop after
// the two-account pool.
func TestAC150RoutesResponsesOAuthPassthroughNonJSON2xxExhaustionSingleTerminal(t *testing.T) {
	const primaryID, backupID = int64(9951), int64(9952)
	upstream := &ac150NonJSONUpstream{
		bodies: map[int64]string{primaryID: ac150NonJSONRaw, backupID: ac150NonJSONRaw},
		types:  map[int64]string{primaryID: "text/plain", backupID: "text/plain"},
	}
	var counter *ac150CountingWriter
	router := newAC150NonJSONRouter(t, service.PlatformOpenAI, ac150NonJSONOAuthAccount(primaryID, 0), ac150NonJSONOAuthAccount(backupID, 1), upstream, &counter)

	rec := serveAC150NonJSON(router, "/v1/responses", `{"model":"gpt-5.4","stream":false,"input":"AC150 routes oauth synthetic"}`)

	ids, paths := upstream.dispatches()
	require.Equal(t, []int64{primaryID, backupID}, ids)
	require.Equal(t, []string{"/backend-api/codex/responses", "/backend-api/codex/responses"}, paths)
	wire := rec.Body.String()
	require.Equal(t, http.StatusBadGateway, rec.Code, wire)
	require.Contains(t, rec.Header().Get("Content-Type"), "application/json")
	require.True(t, gjson.Valid(wire), "client must receive one valid JSON error: %s", wire)
	require.NotContains(t, wire, ac150NonJSONRaw)
	require.Equal(t, "upstream_error", gjson.Get(wire, "error.type").String(), wire)
	require.NotNil(t, counter)
	require.Equal(t, 1, counter.bodyWrites, "OAuth exhaustion must write exactly one terminal body")
}
