//go:build unit

package service

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestV06AC92ComposerDescribesEachImageInOrder(t *testing.T) {
	const body = `{"model":"grok-composer-2.5-fast","stream":false,"messages":[{"role":"user","content":[{"type":"text","text":"First:"},{"type":"image_url","image_url":{"url":"data:image/png;base64,QQ=="}},{"type":"text","text":"Second:"},{"type":"image_url","image_url":{"url":"data:image/png;base64,Qg=="}}]}]}`
	const first = `{"model":"grok-build-0.1","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Alpha"}]}],"usage":{"input_tokens":11,"output_tokens":7}}`
	const second = `{"model":"grok-build-0.1","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Beta"}]}],"usage":{"input_tokens":13,"output_tokens":2}}`
	const chat = `{"model":"grok-composer-2.5-fast","choices":[{"message":{"role":"assistant","content":"Composer fixture reply"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":5}}`
	for _, tc := range []struct {
		name, secondReply string
		wantOK            bool
	}{
		{"both images described", second, true},
		{"second description empty", `{"output":[],"usage":{"input_tokens":13,"output_tokens":2}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, c, svc, account, upstream := setupGrokChatVisionWire(body, nil)
			c.Request.Header.Set("Content-Type", "application/json")
			upstream.responses = []*http.Response{
				grokCompactWireReply(http.StatusOK, first), grokCompactWireReply(http.StatusOK, tc.secondReply),
				grokCompactWireReply(http.StatusOK, chat),
			}
			result, err := svc.ForwardAsChatCompletions(c.Request.Context(), c, account, []byte(body), "", "")
			wantRequests := 2
			if tc.wantOK {
				wantRequests = 3
			}
			require.Len(t, upstream.requests, wantRequests)
			for i, url := range []string{"data:image/png;base64,QQ==", "data:image/png;base64,Qg=="} {
				require.Equal(t, xai.DefaultCLIBaseURL+"/responses", upstream.requests[i].URL.String())
				require.Empty(t, upstream.requests[i].Header.Get(grokConversationIDHeader))
				wire := gjson.ParseBytes(upstream.bodies[i])
				require.Equal(t, "grok-build-0.1", wire.Get("model").String())
				require.Len(t, wire.Get("input.0.content").Array(), 2)
				require.Equal(t, url, wire.Get("input.0.content.1.image_url").String())
			}
			if !tc.wantOK {
				require.ErrorContains(t, err, "empty description")
				require.Nil(t, result)
				require.Equal(t, http.StatusBadGateway, rec.Code)
				require.NotContains(t, rec.Body.String(), "Composer fixture reply")
				return
			}
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, xai.DefaultCLIBaseURL+"/chat/completions", upstream.requests[2].URL.String())
			require.Equal(t, strings.Join([]string{"First:", "Image 1 description: Alpha", "Second:", "Image 2 description: Beta"}, "\n\n"), gjson.GetBytes(upstream.bodies[2], "messages.0.content").String())
			require.NotContains(t, string(upstream.bodies[2]), "image_url")
			require.Contains(t, rec.Body.String(), "Composer fixture reply")
			require.Equal(t, 27, result.Usage.InputTokens)
			require.Equal(t, 14, result.Usage.OutputTokens)
			require.Len(t, result.AuxiliaryUsages, 1)
			require.Equal(t, 24, result.AuxiliaryUsages[0].Usage.InputTokens)
			require.Equal(t, 9, result.AuxiliaryUsages[0].Usage.OutputTokens)
		})
	}
}
