package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Synthetic declarative items only. No tool is executed.
func TestApplyCodexOAuthTransform_ItemReferenceUniquePairingMatchesCall(t *testing.T) {
	reqBody := map[string]any{
		"model": "gpt-5.2",
		"input": []any{
			map[string]any{"type": "custom_tool_call", "call_id": "call_1", "name": "shell", "input": "pwd"},
			map[string]any{"type": "item_reference", "id": "call_1"},
			map[string]any{"type": "custom_tool_call_output", "call_id": "call_1", "output": "ok"},
		},
		"tool_choice": "auto",
	}

	applyCodexOAuthTransform(reqBody, false, false)

	input, ok := reqBody["input"].([]any)
	require.True(t, ok)
	require.Len(t, input, 3)
	call, _ := input[0].(map[string]any)
	ref, _ := input[1].(map[string]any)
	out, _ := input[2].(map[string]any)
	require.Equal(t, "ctc_1", ref["id"])
	require.Equal(t, call["call_id"], ref["id"])
	require.Equal(t, call["call_id"], out["call_id"])
}

func TestApplyCodexOAuthTransform_ItemReferenceCollidingWithRealItemIDIsUnchanged(t *testing.T) {
	reqBody := map[string]any{
		"model": "gpt-5.2",
		"input": []any{
			map[string]any{"type": "message", "id": "call_1", "role": "user", "content": []any{}},
			map[string]any{"type": "item_reference", "id": "call_1"},
		},
		"tool_choice": "auto",
	}

	applyCodexOAuthTransform(reqBody, false, false)

	input, ok := reqBody["input"].([]any)
	require.True(t, ok)
	ref, ok := input[len(input)-1].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "item_reference", ref["type"])
	require.Equal(t, "call_1", ref["id"])
}

func TestForward_OAuthNormalItemReferenceCollisionReachesUpstreamUnchanged(t *testing.T) {
	body := `{"model":"gpt-5.1-codex","stream":true,"store":true,"instructions":"x","input":[` +
		`{"type":"message","id":"call_1","role":"user","content":[]},` +
		`{"type":"item_reference","id":"call_1"}]}`

	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(nil))
	c.Request.Header.Set("User-Agent", "codex_cli_rs/0.1.0")
	c.Request.Header.Set("Content-Type", "application/json")

	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(
			"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"output\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n" +
				"data: [DONE]\n\n")),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &Account{
		ID: 602, Name: "t52-collision", Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Concurrency: 1, Status: StatusActive, Schedulable: true, RateMultiplier: f64p(1),
		Credentials: map[string]any{"access_token": "oauth-token", "chatgpt_account_id": "chatgpt-account"},
		Extra:       map[string]any{"openai_passthrough": false},
	}

	_, err := svc.Forward(context.Background(), c, account, []byte(body))
	require.NoError(t, err)
	require.NotNil(t, upstream.lastBody)
	input := gjson.GetBytes(upstream.lastBody, "input").Array()
	require.Len(t, input, 2)
	require.Equal(t, "call_1", input[1].Get("id").String())
}

func TestForward_OAuthCrossTurnItemReferenceRemainsStableAcrossAccounts(t *testing.T) {
	body := []byte(`{"model":"gpt-5.1-codex","stream":true,"instructions":"fixture","input":[` +
		`{"type":"message","id":"call_local","role":"user","content":[]},` +
		`{"type":"item_reference","id":"call_local"},` +
		`{"type":"item_reference","id":"call_previous"}]}`)
	original := bytes.Clone(body)
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Request.Header.Set("User-Agent", "codex_cli_rs/0.1.0")
	c.Request.Header.Set("Content-Type", "application/json")

	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		{
			StatusCode: http.StatusServiceUnavailable,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"fixture unavailable"}}`)),
		},
		{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body: io.NopCloser(strings.NewReader(
				"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_fixture\",\"output\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n")),
		},
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &Account{
		ID: 603, Name: "fixture-first", Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Concurrency: 1, Status: StatusActive, Schedulable: true, RateMultiplier: f64p(1),
		Credentials: map[string]any{"access_token": "fixture-first", "chatgpt_account_id": "fixture-first"},
		Extra:       map[string]any{"openai_passthrough": false},
	}
	other := *account
	other.ID, other.Name = 604, "fixture-second"
	other.Credentials = map[string]any{"access_token": "fixture-second", "chatgpt_account_id": "fixture-second"}
	_, err := svc.Forward(c.Request.Context(), c, account, body)
	var failover *UpstreamFailoverError
	require.ErrorAs(t, err, &failover)
	require.Equal(t, http.StatusServiceUnavailable, failover.StatusCode)
	require.False(t, c.Writer.Written())
	result, err := svc.Forward(c.Request.Context(), c, &other, body)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Contains(t, rec.Body.String(), `"id":"resp_fixture"`)
	require.Equal(t, original, body)
	require.Len(t, upstream.bodies, 2)
	for _, sent := range upstream.bodies {
		input := gjson.GetBytes(sent, "input").Array()
		require.Len(t, input, 3)
		require.False(t, input[0].Get("id").Exists())
		require.Equal(t, "call_local", input[1].Get("id").String())
		require.Equal(t, "fc_previous", input[2].Get("id").String())
	}
	require.Equal(t, "Bearer fixture-first", upstream.requests[0].Header.Get("Authorization"))
	require.Equal(t, "Bearer fixture-second", upstream.requests[1].Header.Get("Authorization"))
}
