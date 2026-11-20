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
