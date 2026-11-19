package service

import (
	"bytes"
	"mime/multipart"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGrokT27ImageGeometry(t *testing.T) {
	for _, tt := range []struct {
		name, input, want string
	}{
		{"size-only", `{"size":"2048x1152","quality":"medium"}`, `{"resolution":"2k","aspect_ratio":"16:9","quality":"medium"}`},
		{"nearest supported portrait", `{"size":"1000x1501"}`, `{"resolution":"2k","aspect_ratio":"2:3"}`},
		{"tier without aspect", `{"size":"1K"}`, `{"resolution":"1k"}`},
		{"explicit geometry", `{"size":"2048x1152","resolution":"1K","aspect_ratio":"1:1"}`, `{"resolution":"1k","aspect_ratio":"1:1"}`},
		{"explicit resolution only", `{"size":"2048x1152","resolution":"1k"}`, `{"resolution":"1k","aspect_ratio":"16:9"}`},
		{"explicit aspect only", `{"size":"1024x1024","aspect_ratio":"3:2"}`, `{"resolution":"1k","aspect_ratio":"3:2"}`},
		{"explicit unknown geometry", `{"size":"1024x1024","resolution":"provider-value","aspect_ratio":"provider-ratio"}`, `{"resolution":"provider-value","aspect_ratio":"provider-ratio"}`},
		{"invalid size", `{"size":"unknown"}`, `{}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			out, contentType, err := sanitizeGrokMediaForwardBody(GrokMediaEndpointImagesGenerations, []byte(tt.input), "application/json")
			require.NoError(t, err)
			require.Equal(t, "application/json", contentType)
			require.JSONEq(t, tt.want, string(out))
			again, err := applyGrokImagineImageGeometry(out)
			require.NoError(t, err)
			require.Equal(t, out, again)
		})
	}
}

func TestGrokT27VideoGeometryIsNotRewritten(t *testing.T) {
	payload := []byte(`{"size":"2048x1152","resolution":"720p","aspect_ratio":"16:9"}`)
	for _, endpoint := range []GrokMediaEndpoint{GrokMediaEndpointVideosGenerations, GrokMediaEndpointVideosEdits, GrokMediaEndpointVideosExtensions} {
		out, contentType, err := sanitizeGrokMediaForwardBody(endpoint, payload, "application/json")
		require.NoError(t, err)
		require.Equal(t, payload, out)
		require.Equal(t, "application/json", contentType)
	}
}

func TestGrokT25MediaFieldsRespectOfficialURLAndRejectTruncatedMultipart(t *testing.T) {
	for _, tt := range []struct {
		endpoint   GrokMediaEndpoint
		body, want string
	}{
		{GrokMediaEndpointImagesEdits,
			`{"model":"grok-imagine","image":{"url":"https://official.test/one","image_url":"https://legacy.test/one"},"images":[{"image_url":"https://legacy.test/two"}],"mask":{"image_url":"https://legacy.test/mask"}}`,
			`{"model":"grok-imagine-image-quality","image":{"url":"https://official.test/one"},"images":[{"url":"https://legacy.test/two"}],"mask":{"url":"https://legacy.test/mask"}}`},
		{GrokMediaEndpointVideosGenerations,
			`{"model":"grok-imagine-video-1.5","reference_images":[{"image_url":"https://legacy.test/one"},{"url":"https://official.test/two","image_url":"https://legacy.test/two"}]}`,
			`{"model":"grok-imagine-video-1.5","reference_images":[{"url":"https://legacy.test/one"},{"url":"https://official.test/two"}]}`},
	} {
		out, _, err := normalizeGrokMediaForwardBody(tt.endpoint, []byte(tt.body), "application/json")
		require.NoError(t, err)
		require.JSONEq(t, tt.want, string(out))
	}

	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	require.NoError(t, writer.WriteField("size", "1024x1024"))
	require.NoError(t, writer.WriteField("prompt", "fixture"))
	// No terminal boundary: the earlier complete field must not be forwarded.
	out, _, err := prepareGrokMediaForwardBody(GrokMediaEndpointImagesEdits, buf.Bytes(), writer.FormDataContentType())
	require.Error(t, err)
	require.Nil(t, out)
}

func TestGrokT27ResponsesInputNullNormalization(t *testing.T) {
	const compact = `{"type":"compaction","encrypted_content":"opaque","optional":null,"nested":[null,{"keep":null}]}`
	const compactSummary = `{"type":"compaction_summary","opaque":{"value":null}}`
	body := []byte(`{"metadata": { "keep": null },"input":[null,{"type":"reasoning","content":null,"summary":[{"text":"hello","extra":null}]},{"type":"message","content":[null,{"type":"input_text","text":"hello","big":9007199254740993,"nested":` + compactSummary + `}],"extra":{"nil":null,"false":false,"zero":0,"empty":""}},` + compact + `]}`)
	out, err := sanitizeGrokInputNulls(body)
	require.NoError(t, err)
	require.Contains(t, string(out), `"metadata": { "keep": null }`)
	require.JSONEq(t, `[{"type":"reasoning","summary":[{"text":"hello"}]},{"type":"message","content":[{"type":"input_text","text":"hello","big":9007199254740993,"nested":`+compactSummary+`}],"extra":{"false":false,"zero":0,"empty":""}},`+compact+`]`, gjson.GetBytes(out, "input").Raw)
	require.Equal(t, "9007199254740993", gjson.GetBytes(out, "input.1.content.0.big").Raw)

	out, err = sanitizeGrokInputNulls([]byte(`{"input":{"type":"message","nullable":null,"empty":[]}}`))
	require.NoError(t, err)
	require.JSONEq(t, `{"input":{"type":"message","empty":[]}}`, string(out))
	for _, unchanged := range []string{`{"input":"literal null"}`, `{"input":[]}`, `{"input":` + compact + `}`, `{"input":[` + compactSummary + `]}`} {
		out, err := sanitizeGrokInputNulls([]byte(unchanged))
		require.NoError(t, err)
		require.Equal(t, unchanged, string(out))
	}
}
