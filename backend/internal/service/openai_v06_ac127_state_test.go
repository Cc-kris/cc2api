package service

import (
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestV06AC127SuccessfulReplayRebindsOnlyTheCurrentSession(t *testing.T) {
	const request = `{"model":"claude-sonnet-4-5","max_tokens":16,"messages":[{"role":"user","content":"lookup"},{"role":"assistant","content":[{"type":"tool_use","id":"call_fixture","name":"lookup","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_fixture","content":"found"}]}]}`
	const unavailable = `{"error":{"message":"previous_response_id is not available for this user","type":"invalid_request_error"}}`
	const model = "gpt-5.3-codex"
	for _, tc := range []struct {
		name, errorBody string
		status          int
		wantReplay      bool
	}{
		{"exact unavailable on 404", unavailable, http.StatusNotFound, true},
		{"exact text on 403", unavailable, http.StatusForbidden, false},
		{"qualified message on 400", `{"error":{"message":"previous_response_id is not available for this user in this project"}}`, http.StatusBadRequest, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, _ := newOpenAIV06RawPatchTestContext()
			first.Request.URL.Path = "/v1/messages"
			first.Set("api_key", &APIKey{ID: 127})
			other, _ := newOpenAIV06RawPatchTestContext()
			other.Set("api_key", &APIKey{ID: 128})
			ctx := first.Request.Context()
			account := newOpenAIV06RawPatchAccount()
			account.ID = 127
			const seed = "fixture-session"
			upstream := &httpUpstreamRecorder{responses: []*http.Response{newOpenAIV06RawPatchTestResponse(tc.status, tc.errorBody)}}
			if tc.wantReplay {
				upstream.responses = append(upstream.responses, openAICompatSSECompletedResponse("resp_rebound", model), openAICompatSSECompletedResponse("resp_followup", model))
			}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			svc.bindOpenAICompatSessionResponseID(ctx, first, account, seed, "resp_expired")
			svc.bindOpenAICompatSessionResponseID(ctx, other, account, seed, "resp_other")
			_, err := svc.ForwardAsAnthropic(ctx, first, account, []byte(request), seed, model)
			require.NotEmpty(t, upstream.bodies)
			require.Equal(t, "resp_expired", gjson.GetBytes(upstream.bodies[0], "previous_response_id").String())
			require.Equal(t, "resp_other", svc.getOpenAICompatSessionResponseID(ctx, other, account, seed))
			if !tc.wantReplay {
				require.Error(t, err)
				require.Len(t, upstream.bodies, 1)
				require.Equal(t, "resp_expired", svc.getOpenAICompatSessionResponseID(ctx, first, account, seed))
				return
			}
			require.NoError(t, err)
			require.Len(t, upstream.bodies, 2)
			require.False(t, gjson.GetBytes(upstream.bodies[1], "previous_response_id").Exists())
			require.Equal(t, "resp_rebound", svc.getOpenAICompatSessionResponseID(ctx, first, account, seed))

			next, _ := newOpenAIV06RawPatchTestContext()
			next.Request.URL.Path = "/v1/messages"
			next.Set("api_key", &APIKey{ID: 127})
			_, err = svc.ForwardAsAnthropic(next.Request.Context(), next, account, []byte(`{"model":"claude-sonnet-4-5","max_tokens":16,"messages":[{"role":"user","content":"continue"}]}`), seed, model)
			require.NoError(t, err)
			require.Len(t, upstream.bodies, 3)
			require.Equal(t, "resp_rebound", gjson.GetBytes(upstream.bodies[2], "previous_response_id").String())
		})
	}
}
