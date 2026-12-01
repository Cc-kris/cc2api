package service

import (
	"bytes"
	"io"
	"net/http"
	"testing"
	"testing/iotest"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestV06AC125ChunkedLargeInputForwardRawPatchAndFallback(t *testing.T) {
	// Keep an escaped byte sequence in the raw form so a reserialization of
	// the input is detectable independently of its decoded value.
	var body bytes.Buffer
	body.WriteString(`{ "model":"test-text", "input":"\u0009`)
	body.Write(bytes.Repeat([]byte{'x'}, 2<<20))
	rawPrefix := body.Bytes()
	const suffix = `", "metadata":{"value":9007199254740993}`
	for _, tc := range []struct {
		name, extra string
		decoded     bool
	}{
		{name: "noop"},
		{name: "patch", extra: `, "reasoning":{"effort":"minimal"}`},
		{name: "decoded fallback", extra: `, "reasoning":{"effort":"low","effort":"minimal"}`, decoded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := append(bytes.Clone(rawPrefix), (suffix + tc.extra + ` } `)...)
			c, _ := newOpenAIV06RawPatchTestContext()
			c.Request.Body = io.NopCloser(iotest.HalfReader(bytes.NewReader(original)))
			c.Request.ContentLength = -1
			c.Request.TransferEncoding = []string{"chunked"}
			read, err := httputil.ReadRequestBodyWithPrealloc(c.Request)
			require.NoError(t, err)
			require.True(t, bytes.Equal(original, read), "chunked reader changed the request bytes")
			upstream := &httpUpstreamSequenceRecorder{responses: []*http.Response{newOpenAIV06RawPatchTestResponse(http.StatusOK, `{"id":"resp_local","model":"test-text","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`)}}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: openAIV06InspectUpstream{
				httpUpstreamSequenceRecorder: upstream,
				inspect: func() {
					_, cached := c.Get(OpenAIParsedRequestBodyKey)
					require.Equal(t, tc.decoded, cached)
				},
			}}
			_, err = svc.Forward(c.Request.Context(), c, newOpenAIV06RawPatchAccount(), read)
			require.NoError(t, err)
			require.Len(t, upstream.bodies, 1)
			wire := upstream.bodies[0]
			require.True(t, bytes.Equal(original, read), "Forward mutated its input buffer")
			input := gjson.GetBytes(original, "input")
			sent := gjson.GetBytes(wire, "input")
			require.True(t, sent.Str == input.Str, "Forward changed decoded input")
			require.Equal(t, "9007199254740993", gjson.GetBytes(wire, "metadata.value").Raw)
			switch tc.name {
			case "noop":
				require.True(t, bytes.Equal(original, wire), "no-op request changed")
			case "patch":
				want := bytes.Replace(original, []byte(`"effort":"minimal"`), []byte(`"effort":"none"`), 1)
				require.True(t, bytes.Equal(want, wire), "raw patch changed bytes outside the target")
			default:
				require.Equal(t, `{"effort":"none"}`, gjson.GetBytes(wire, "reasoning").Raw)
			}
		})
	}
}
