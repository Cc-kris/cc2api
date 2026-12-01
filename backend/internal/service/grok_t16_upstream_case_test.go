//go:build unit

package service

// T16 本地逐例对照：把上游 45b51a8ac（PR #8465）grok_*_test 中与本地实现
// 同层的精确断言固定成永久用例。只做契约兼容，不引入真实网络/供应商。
//
// 对照来源（只读）：
//   - internal/service/grok_media_image_geometry_test.go
//   - internal/service/grok_p2_test.go（model 作用域的调度过滤）
// 对应差异记录见 task-evidence.md 的「T16 上游测试路径对照」。

import (
	"bytes"
	"context"
	"mime/multipart"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// 上游 TestApplyGrokImagineImageGeometryMapsOpenAISize：
// OpenAI size 必须落到 2k + 最近宽高比，且 size 不再转发。
func TestGrokT16UpstreamImageGeometryMapsOpenAISize(t *testing.T) {
	t.Parallel()

	out, err := applyGrokImagineImageGeometry([]byte(`{"model":"grok-imagine-image-2.0","prompt":"hi","size":"1152x1536"}`))
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(out, "size").Exists())
	require.Equal(t, "2k", gjson.GetBytes(out, "resolution").String())
	require.Equal(t, "3:4", gjson.GetBytes(out, "aspect_ratio").String())
}

// 上游 TestApplyGrokImagineImageGeometryKeepsClientGeometry：
// 客户端显式 resolution 只做大小写归一，aspect_ratio 原样保留。
func TestGrokT16UpstreamImageGeometryKeepsClientGeometry(t *testing.T) {
	t.Parallel()

	out, err := applyGrokImagineImageGeometry([]byte(`{"size":"1024x1024","resolution":"2K","aspect_ratio":"16:9"}`))
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(out, "size").Exists())
	require.Equal(t, "2k", gjson.GetBytes(out, "resolution").String())
	require.Equal(t, "16:9", gjson.GetBytes(out, "aspect_ratio").String())
}

// 上游 TestSanitizeGrokMediaForwardBodyConvertsImageSize。
func TestGrokT16UpstreamSanitizeConvertsImageSize(t *testing.T) {
	t.Parallel()

	out, contentType, err := sanitizeGrokMediaForwardBody(
		GrokMediaEndpointImagesGenerations,
		[]byte(`{"model":"grok-imagine-image","prompt":"hi","size":"1024x1024"}`),
		"application/json",
	)
	require.NoError(t, err)
	require.Equal(t, "application/json", contentType)
	require.False(t, gjson.GetBytes(out, "size").Exists())
	require.Equal(t, "1k", gjson.GetBytes(out, "resolution").String())
	require.Equal(t, "1:1", gjson.GetBytes(out, "aspect_ratio").String())
}

// 上游 TestGrokImagineAspectRatioFromSize 的完整宽度表。
func TestGrokT16UpstreamImagineAspectRatioTable(t *testing.T) {
	t.Parallel()

	for size, want := range map[string]string{
		"1024x1024": "1:1",
		"1152x1536": "3:4",
		"1536x1152": "4:3",
		"1792x1024": "16:9",
	} {
		require.Equal(t, want, grokImagineAspectRatioFromSize(size), size)
	}
}

// 上游 TestParseGrokMediaRequestKeepsImageResolutionOutOfVideoNormalize
// 的线上等价断言：表单图片编辑的 resolution 不得进入视频计费归一化，
// 转发出去的是小写图片分辨率而不是被当作视频档位。
func TestGrokT16UpstreamMultipartImageResolutionStaysOutOfVideoBilling(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	require.NoError(t, writer.WriteField("model", "grok-imagine-image-2.0"))
	require.NoError(t, writer.WriteField("prompt", "fixture"))
	require.NoError(t, writer.WriteField("size", "1024x1024"))
	require.NoError(t, writer.WriteField("resolution", "2K"))
	require.NoError(t, writer.WriteField("aspect_ratio", "16:9"))
	require.NoError(t, writer.Close())

	multipartBody := buf.Bytes()
	multipartContentType := writer.FormDataContentType()
	info := ParseGrokMediaRequest(multipartContentType, multipartBody)
	require.Equal(t, "2K", info.imageResolution)
	require.Equal(t, "16:9", info.aspectRatio)
	require.NotEqual(t, VideoBillingResolution480P, info.Resolution,
		"explicit image resolution must not be rewritten to the video default")

	body, contentType, err := prepareGrokMediaForwardBody(
		GrokMediaEndpointImagesEdits, multipartBody, multipartContentType)
	require.NoError(t, err)
	out, _, err := sanitizeGrokMediaForwardBody(GrokMediaEndpointImagesEdits, body, contentType)
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(out, "size").Exists())
	require.Equal(t, "2k", gjson.GetBytes(out, "resolution").String())
	require.Equal(t, "16:9", gjson.GetBytes(out, "aspect_ratio").String())
}

// 上游 TestGrokModelQuotaBlockFiltersMappedUpstreamModel：账号级 model_mapping
// 把别名指到被限流的 grok 模型时，该别名也必须从调度中排除；兄弟模型不受影响。
func TestGrokT16UpstreamQuotaBlockFiltersMappedUpstreamModel(t *testing.T) {
	accountID := time.Now().UnixNano()%1_000_000_000 + 96000
	now := time.Now()
	markGrokModelQuotaBlock(accountID, "grok-4.5", now.Add(time.Hour), now)

	account := &Account{
		ID:       accountID,
		Platform: PlatformGrok,
		Type:     AccountTypeOAuth,
		Credentials: map[string]any{
			"model_mapping": map[string]any{"gpt-*": "grok-4.5"},
		},
	}

	require.True(t, account.isModelRateLimitedWithContext(context.Background(), "gpt-5"),
		"alias mapped to the blocked upstream model must be filtered")
	require.Positive(t, account.GetModelRateLimitRemainingTimeWithContext(context.Background(), "gpt-5"))
	require.False(t, account.isModelRateLimitedWithContext(context.Background(), "grok-4.3"),
		"sibling upstream model must stay schedulable")
}
