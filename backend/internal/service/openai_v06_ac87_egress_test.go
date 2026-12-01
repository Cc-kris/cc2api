//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// V06-AC87 egress fixture. The named unit groups already cover the conversion
// helpers and the identity derivation in isolation; this file drives the real
// service entry points and asserts on the bytes that actually leave sub2api.
//
// Covered here:
//   - Codex agent_message items are flattened in input order and the plaintext
//     encrypted_content field is copied verbatim (never base64-decoded or
//     decrypted by the bridge).
//   - The Grok cache identity is derived only from the stable prefix
//     (instructions/tools/system/developer), is shared by independent prompts
//     with the same prefix, and is absent for unanchored model-only requests.
//
// All transport is an in-process recorder; no network listener, OAuth exchange
// or external service is involved.

const ac87OpaqueCiphertext = "ZW5jcnlwdGVkLXBsYWludGV4dA==" // base64("encrypted-plaintext")

func TestV06AC87AgentMessageEgressIsOrderedAndOpaque(t *testing.T) {
	gin.SetMode(gin.TestMode)

	body := []byte(`{
		"model": "fixture-chat-model",
		"stream": false,
		"input": [
			{"type":"message","role":"system","content":[{"type":"input_text","text":"SYSTEM_PREFIX"}]},
			{"type":"message","role":"developer","content":[{"type":"input_text","text":"DEVELOPER_PREFIX"}]},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"TURN_ONE"}]},
			{"type":"agent_message","id":"amsg_1","author":"/root","recipient":"/root/alpha","content":[
				{"type":"input_text","text":"ENVELOPE_A\n"},
				{"type":"encrypted_content","encrypted_content":"` + ac87OpaqueCiphertext + `"},
				{"type":"text","text":"-TAIL"}
			]},
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ACK"}]},
			{"type":"agent_message","id":"amsg_2","author":"/root/alpha","recipient":"/root","content":"FLAT_ENVELOPE_B"}
		]
	}`)

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")

	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{
			"id":"chatcmpl-ac87","object":"chat.completion","created":0,"model":"fixture-chat-model",
			"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}
		}`)),
	}}
	account := &Account{
		ID:          8801,
		Name:        "ac87-chat-egress",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  "synthetic-chat-key",
			"base_url": "https://openai-compatible.fixture/v1",
		},
	}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}

	_, err := svc.forwardResponsesViaRawChatCompletions(context.Background(), c, account, body)
	require.NoError(t, err)
	require.NotNil(t, upstream.lastReq)
	require.True(t, strings.HasSuffix(upstream.lastReq.URL.Path, "/v1/chat/completions"),
		"Responses->Chat fallback must reach the Chat Completions egress")
	require.Equal(t, "Bearer synthetic-chat-key", upstream.lastReq.Header.Get("Authorization"))

	wire := upstream.lastBody
	messages := gjson.GetBytes(wire, "messages").Array()
	require.Len(t, messages, 5, "wire: %s", string(wire))
	require.Equal(t, []string{"system", "user", "user", "assistant", "user"}, []string{
		messages[0].Get("role").String(),
		messages[1].Get("role").String(),
		messages[2].Get("role").String(),
		messages[3].Get("role").String(),
		messages[4].Get("role").String(),
	})
	// The converter merges system/developer prompts into the system message.
	require.Equal(t, "SYSTEM_PREFIX\n\nDEVELOPER_PREFIX", messages[0].Get("content").String())
	require.Equal(t, "TURN_ONE", messages[1].Get("content").String())
	require.Equal(t, "ENVELOPE_A\n"+ac87OpaqueCiphertext+"-TAIL", messages[2].Get("content").String(),
		"agent_message fragments must be joined in declaration order")
	require.Equal(t, "ACK", messages[3].Get("content").String())
	require.Equal(t, "FLAT_ENVELOPE_B", messages[4].Get("content").String())

	// The encrypted_content value is opaque transport for custom providers: it
	// must cross the bridge byte-for-byte, not as a decoded plaintext.
	require.Contains(t, string(wire), `"ENVELOPE_A\n`+ac87OpaqueCiphertext+`-TAIL"`)
	require.NotContains(t, string(wire), "encrypted-plaintext",
		"the bridge must not base64-decode encrypted_content")
	require.NotContains(t, string(wire), `"agent_message"`,
		"agent_message items must not survive as a Responses-only type on the Chat wire")
}

func TestV06AC87GrokCacheIdentityEgressUsesStablePrefixOnly(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const (
		instructions = `"instructions":"STABLE_INSTRUCTION"`
		system       = `{"role":"system","content":"STABLE_SYSTEM"}`
		developer    = `{"role":"developer","content":"STABLE_DEVELOPER"}`
		lookupTool   = `{"type":"function","name":"lookup","parameters":{"type":"object"}}`
	)
	request := func(tools, systemItem, userContent string) []byte {
		return []byte(`{"model":"grok","stream":false,` + instructions +
			`,"tools":[` + tools + `],"input":[` + systemItem + `,` + developer +
			`,{"role":"user","content":"` + userContent + `"}]}`)
	}

	firstBody := request(lookupTool, system, "Question A")
	secondBody := request(lookupTool, system, "Question B")
	differentToolsBody := request(`{"type":"function","name":"search","parameters":{"type":"object"}}`, system, "Question A")
	differentSystemBody := request(lookupTool, `{"role":"system","content":"OTHER_SYSTEM"}`, "Question A")
	unanchoredBody := []byte(`{"model":"grok","stream":false}`)

	account := healthyGrokOAuthGatewayTestAccount(8802, "synthetic-access-token")
	repo := &grokQuotaAccountRepo{
		mockAccountRepoForPlatform: &mockAccountRepoForPlatform{
			accountsByID: map[int64]*Account{account.ID: account},
		},
	}
	completed := func(id string) *http.Response {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{
				"id":"` + id + `","object":"response","model":"grok-4.5","status":"completed",
				"output":[],"usage":{"input_tokens":10,"output_tokens":1}
			}`)),
		}
	}
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		completed("resp_ac87_1"), completed("resp_ac87_2"), completed("resp_ac87_3"),
		completed("resp_ac87_4"), completed("resp_ac87_5"),
	}}
	svc := &OpenAIGatewayService{
		httpUpstream:      upstream,
		grokTokenProvider: NewGrokTokenProvider(repo, nil),
		accountRepo:       repo,
	}

	call := func(body []byte) {
		t.Helper()
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
		c.Set("api_key", &APIKey{ID: 8802})
		_, err := svc.forwardGrokResponses(context.Background(), c, account, body, "grok", false, time.Now())
		require.NoError(t, err)
	}

	call(firstBody)
	call(secondBody)
	call(differentToolsBody)
	call(differentSystemBody)
	call(unanchoredBody)

	require.Len(t, upstream.bodies, 5)
	require.True(t, strings.HasSuffix(upstream.requests[0].URL.Path, "/responses"))

	firstIdentity := gjson.GetBytes(upstream.bodies[0], "prompt_cache_key").String()
	secondIdentity := gjson.GetBytes(upstream.bodies[1], "prompt_cache_key").String()
	require.NotEmpty(t, firstIdentity, "a stable prefix must produce an egress cache identity")
	require.Equal(t, firstIdentity, secondIdentity,
		"independent prompts sharing the same stable prefix must reuse one cache identity")
	require.Equal(t, firstIdentity, upstream.requests[0].Header.Get(grokConversationIDHeader))
	require.Equal(t, secondIdentity, upstream.requests[1].Header.Get(grokConversationIDHeader))

	// Conversation content is not part of the identity and never reaches it.
	require.NotContains(t, firstIdentity, "Question A")
	require.NotContains(t, secondIdentity, "Question B")
	require.NotContains(t, string(upstream.bodies[0]), "first_user")
	require.Contains(t, string(upstream.bodies[0]), "STABLE_INSTRUCTION",
		"the stable instructions prefix must still be forwarded")
	require.Contains(t, string(upstream.bodies[0]), "STABLE_SYSTEM")
	require.Contains(t, string(upstream.bodies[0]), "STABLE_DEVELOPER")

	// Prefix fields are all part of the identity: a different tool set or a
	// different system/developer prompt must not share it.
	require.NotEqual(t, firstIdentity, gjson.GetBytes(upstream.bodies[2], "prompt_cache_key").String(),
		"tools belong to the stable prefix")
	require.NotEqual(t, firstIdentity, gjson.GetBytes(upstream.bodies[3], "prompt_cache_key").String(),
		"system/developer prompts belong to the stable prefix")

	// No anchor: a model-only request must not mint a shared model-only
	// identity, neither in the body nor in the routing header.
	require.False(t, gjson.GetBytes(upstream.bodies[4], "prompt_cache_key").Exists(),
		"model-only requests must not produce a cache identity")
	require.Empty(t, upstream.requests[4].Header.Get(grokConversationIDHeader),
		"model-only requests must not produce a routing header identity")
}
