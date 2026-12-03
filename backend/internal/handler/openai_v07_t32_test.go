package handler

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// V07-AC58: 读取阶段的 413 进入错误透传链；无规则命中时保持默认 413。
func TestAC58OpenAIResponsesBodyTooLargeUsesPassthroughRule413(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const custom = "custom too large"
	for _, tc := range []struct {
		name        string
		passthrough bool
		wantStatus  int
		wantMessage string
	}{
		{"no rule keeps default 413", false, http.StatusRequestEntityTooLarge, "上传的图片太大，请压缩上传的图片"},
		{"matching rule overrides 413", true, http.StatusTeapot, custom},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &OpenAIGatewayHandler{}
			if tc.passthrough {
				h.errorPassthroughService = service.NewErrorPassthroughService(ac150ChatRuleRepository{rule: &model.ErrorPassthroughRule{
					ID: 2, Name: "body too large", Enabled: true, Platforms: []string{service.PlatformOpenAI},
					ErrorCodes: []int{http.StatusRequestEntityTooLarge}, MatchMode: model.MatchModeAny,
					PassthroughCode: false, ResponseCode: intPtrForT32(http.StatusTeapot),
					PassthroughBody: false, CustomMessage: stringPtrForT32(custom),
				}}, nil)
			}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

			handled := h.writeBodyTooLargePassthrough(c, http.StatusRequestEntityTooLarge, "上传的图片太大，请压缩上传的图片")
			if !tc.passthrough {
				require.False(t, handled)
				require.Equal(t, 0, rec.Body.Len())
				return
			}
			require.True(t, handled)
			require.Equal(t, tc.wantStatus, rec.Code)
			require.Equal(t, tc.wantMessage, gjson.Get(rec.Body.String(), "error.message").String())
		})
	}
}

func intPtrForT32(v int) *int          { return &v }
func stringPtrForT32(v string) *string { return &v }

// V07-AC58: 不含候选标记的启动请求不进入整解码，分配次数为零。
func TestAC58NormalizeCodexBootstrapPrecheckSkipsNonCandidate(t *testing.T) {
	body := []byte(`{"model":"gpt-5","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}]}`)
	got, changed := normalizeCodexDelegationBootstrap(body)
	require.False(t, changed)
	require.Equal(t, body, got)
	got, changed = normalizeCodexAutomationBootstrap(body)
	require.False(t, changed)
	require.Equal(t, body, got)

	allocs := testing.AllocsPerRun(100, func() {
		_, _ = normalizeCodexDelegationBootstrap(body)
		_, _ = normalizeCodexAutomationBootstrap(body)
	})
	require.Zero(t, allocs)
}

// V07-AC58: 使用 \u 转义拼写的候选仍需被识别，precheck 不得漏判。
// "\u0066" is "f", so the type value below only spells function_call_output
// through an escape and the literal byte string is absent from the body.
func TestAC58NormalizeCodexDelegationBootstrapEscapedCandidate(t *testing.T) {
	escaped := []byte(`{"model":"gpt-5","input":[{"type":"\u0066unction_call_output","namespace":"codex_app","name":"create_thread","output":"` + delegationEnvelope + `"}]}`)
	require.False(t, bytes.Contains(escaped, []byte("function_call_output")))
	require.True(t, mayContainCodexCallOutputCandidate(escaped, "create_thread"))
	got, changed := normalizeCodexDelegationBootstrap(escaped)
	require.True(t, changed)
	require.Equal(t, "message", gjson.GetBytes(got, "input.0.type").String())
}
