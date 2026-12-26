package service

import (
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

const deepSeekSecondInputImageDataURI = "data:image/png;base64,BAUG"

func TestNormalizeDeepSeekResponsesRequestBodyDedupesRepeatedInputImage(t *testing.T) {
	t.Parallel()

	mapped := openaiMappedDeepSeekResponsesImageAccount()

	t.Run("same_image_sent_twice_is_sent_once", func(t *testing.T) {
		body := []byte(`{"model":"deepseek-flash","input":[` +
			`{"type":"message","role":"user","content":[{"type":"input_text","text":"first"},{"type":"input_image","image_url":"` + deepSeekInputImageDataURI + `"}]},` +
			`{"type":"message","role":"user","content":[{"type":"input_text","text":"again"},{"type":"input_image","image_url":{"url":"` + deepSeekInputImageDataURI + `"}}]}]}`)
		got := normalizeDeepSeekResponsesRequestBody(mapped, body)

		// 一个图片对象同时携带 image_url 与 url，所以完整图片在负载中出现 2 次。
		require.Equal(t, 2, strings.Count(string(got), deepSeekInputImageDataURI))
		require.Equal(t, "first", gjson.GetBytes(got, "input.0.content.0.text").String())
		require.Equal(t, deepSeekInputImageDataURI, gjson.GetBytes(got, "input.0.content.1.image_url").String())
		require.Equal(t, deepSeekInputImageDataURI, gjson.GetBytes(got, "input.0.content.1.url").String())
		require.Equal(t, "again", gjson.GetBytes(got, "input.1.content.0.text").String())
		require.False(t, gjson.GetBytes(got, "input.1.content.1").Exists(), "重复图片 part 应被移除")
	})

	t.Run("different_images_coexist", func(t *testing.T) {
		body := []byte(`{"model":"deepseek-flash","input":[` +
			`{"type":"message","role":"user","content":[{"type":"input_image","image_url":"` + deepSeekInputImageDataURI + `"}]},` +
			`{"type":"message","role":"user","content":[{"type":"input_image","image_url":"` + deepSeekSecondInputImageDataURI + `"}]},` +
			`{"type":"message","role":"user","content":[{"type":"input_image","image_url":"` + deepSeekInputImageDataURI + `"}]}]}`)
		got := normalizeDeepSeekResponsesRequestBody(mapped, body)

		require.Equal(t, 2, strings.Count(string(got), deepSeekInputImageDataURI))
		require.Equal(t, 2, strings.Count(string(got), deepSeekSecondInputImageDataURI))
		require.Equal(t, deepSeekInputImageDataURI, gjson.GetBytes(got, "input.0.content.0.url").String())
		require.Equal(t, deepSeekSecondInputImageDataURI, gjson.GetBytes(got, "input.1.content.0.url").String())
		require.False(t, gjson.GetBytes(got, "input.2.content.0").Exists(), "第三条是第一张图的重复，应被移除且不影响其他图片")
	})

	t.Run("repeat_across_tool_output_and_user_message_is_deduped", func(t *testing.T) {
		body := []byte(`{"model":"deepseek-flash","input":[` +
			`{"type":"function_call","call_id":"call_image","name":"view_image","arguments":"{}"},` +
			`{"type":"function_call_output","call_id":"call_image","output":[{"type":"input_image","image_url":"` + deepSeekInputImageDataURI + `"}]},` +
			`{"type":"message","role":"user","content":[{"type":"input_text","text":"same?"},{"type":"input_image","image_url":"` + deepSeekInputImageDataURI + `"}]}]}`)
		got := normalizeDeepSeekResponsesRequestBody(mapped, body)

		require.Equal(t, 2, strings.Count(string(got), deepSeekInputImageDataURI))
		// 工具输出里的图片会被提升为独立 user message（input.2），原用户消息移到 input.3。
		require.Equal(t, deepSeekInputImageDataURI, gjson.GetBytes(got, "input.2.content.1.url").String())
		require.Equal(t, "same?", gjson.GetBytes(got, "input.3.content.0.text").String())
		require.False(t, gjson.GetBytes(got, "input.3.content.1").Exists(), "用户消息里的重复图片应被移除")
	})

	t.Run("file_id_parts_are_not_deduped", func(t *testing.T) {
		body := []byte(`{"model":"deepseek-flash","input":[` +
			`{"type":"message","role":"user","content":[{"type":"input_image","file_id":"file-abc"}]},` +
			`{"type":"message","role":"user","content":[{"type":"input_image","file_id":"file-abc"}]}]}`)
		got := normalizeDeepSeekResponsesRequestBody(mapped, body)

		require.Equal(t, "file-abc", gjson.GetBytes(got, "input.0.content.0.file_id").String())
		require.Equal(t, "file-abc", gjson.GetBytes(got, "input.1.content.0.file_id").String())
	})

	t.Run("kimi_native_responses_keeps_repeated_images", func(t *testing.T) {
		kimi := kimiResponsesAccount(OpenAIAPIProtocolResponses, map[string]any{
			OpenAIAPIProtocolResponses: "https://kimi-relay.invalid/v1",
		})
		image := `{"type":"input_image","image_url":"` + deepSeekInputImageDataURI + `"}`
		body := []byte(`{"model":"kimi-k2","input":[{"type":"message","role":"user","content":[` + image + `,` + image + `]}]}`)
		got := normalizeDeepSeekResponsesRequestBody(kimi, body)
		require.Len(t, gjson.GetBytes(got, "input.0.content").Array(), 2)
	})
}

func TestDeepSeekResponsesOutboundImageDedupeOfficialAndRelay(t *testing.T) {
	const officialHost = "api.deepseek.com"
	for _, tc := range []struct {
		name, host  string
		passthrough bool
		wantAlias   bool
	}{
		{name: "native_official", host: officialHost, wantAlias: true},
		{name: "native_relay", host: "deepseek-relay.invalid"},
		{name: "openai_mapped_official_passthrough", host: officialHost, passthrough: true, wantAlias: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := "https://" + tc.host + "/v1"
			account := deepSeekNativeResponsesImageAccount()
			if tc.passthrough {
				account = openaiMappedDeepSeekResponsesImageAccount()
				account.Credentials["base_url"] = base
				account.Extra["openai_passthrough"] = true
			} else {
				account.Credentials["api_base_urls"] = map[string]any{OpenAIAPIProtocolResponses: base}
			}
			account.ID = 604
			account.Concurrency = 1
			account.PrepareSharedSnapshot()
			upstream := &deepSeekOutboundUpstream{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(strings.NewReader(
					`{"id":"resp_deepseek_image_fixture","object":"response","model":"deepseek-flash","output":[],"usage":{"input_tokens":2,"output_tokens":1}}`,
				)),
			}}
			gateway := &OpenAIGatewayService{httpUpstream: upstream, cfg: &config.Config{}}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/responses", nil)
			body := []byte(`{"model":"deepseek-flash","input":[` +
				`{"type":"message","role":"user","content":[{"type":"input_image","image_url":"` + deepSeekInputImageDataURI + `"}]},` +
				`{"type":"message","role":"user","content":[{"type":"input_text","text":"compare"},{"type":"input_image","image_url":"` + deepSeekInputImageDataURI + `"},{"type":"input_image","image_url":"` + deepSeekSecondInputImageDataURI + `"}]}]}`)

			_, err := gateway.Forward(c.Request.Context(), c, account, body)
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Equal(t, 1, upstream.requests)
			require.Equal(t, tc.passthrough, c.GetBool("openai_passthrough"))
			require.NotNil(t, upstream.lastURL)
			require.Equal(t, base+"/responses", upstream.lastURL.String())

			input := gjson.GetBytes(upstream.reqBody, "input").Array()
			require.Len(t, input, 2)
			first := input[0].Get("content").Array()
			second := input[1].Get("content").Array()
			require.Len(t, first, 1)
			require.Len(t, second, 2, "keep the text and the distinct image, not the repeated image part")
			require.Equal(t, "compare", second[0].Get("text").String())
			for _, image := range []struct {
				part gjson.Result
				url  string
			}{{first[0], deepSeekInputImageDataURI}, {second[1], deepSeekSecondInputImageDataURI}} {
				require.Equal(t, "input_image", image.part.Get("type").String())
				require.Equal(t, image.url, image.part.Get("image_url").String())
				if tc.wantAlias {
					require.Equal(t, image.url, image.part.Get("url").String())
				} else {
					require.False(t, image.part.Get("url").Exists(), "relay keeps the original image field shape")
				}
			}
		})
	}
}
