package service

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// V07-T39 / AC71: image uploads are read through a bounded limit+1 read. A part
// above the 50MiB per-part limit is rejected instead of silently truncated, and
// the same bytes are preserved below the limit.

func buildT39ImagesMultipartBody(t *testing.T, imageSize int) ([]byte, string, []byte) {
	t.Helper()
	image := bytes.Repeat([]byte{0xAB}, imageSize)
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	require.NoError(t, writer.WriteField("model", "gpt-image-2"))
	require.NoError(t, writer.WriteField("prompt", "replace background"))
	part, err := writer.CreateFormFile("image", "source.png")
	require.NoError(t, err)
	_, err = part.Write(image)
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	return body.Bytes(), writer.FormDataContentType(), image
}

func parseT39ImagesMultipart(t *testing.T, body []byte, contentType string) (*OpenAIImagesRequest, error) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	req := httptest.NewRequest(http.MethodPost, "/v1/images/edits", bytes.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = req
	return (&OpenAIGatewayService{}).ParseOpenAIImagesRequest(c, body)
}

func TestParseOpenAIImagesRequest_MultipartUploadAbove20MBIsNotTruncated(t *testing.T) {
	body, contentType, image := buildT39ImagesMultipartBody(t, 21<<20)

	parsed, err := parseT39ImagesMultipart(t, body, contentType)
	require.NoError(t, err)
	require.Len(t, parsed.Uploads, 1)
	require.Equal(t, len(image), len(parsed.Uploads[0].Data))
	require.True(t, bytes.Equal(image, parsed.Uploads[0].Data))
}

func TestParseOpenAIImagesRequest_MultipartUploadOverPartLimitIsRejected(t *testing.T) {
	body, contentType, _ := buildT39ImagesMultipartBody(t, openAIImageMaxUploadPartSize+1)

	parsed, err := parseT39ImagesMultipart(t, body, contentType)
	require.Nil(t, parsed)
	require.ErrorIs(t, err, ErrOpenAIImagesUploadPartTooLarge)
	require.ErrorContains(t, err, `field="image"`)
}

func TestParseGrokMediaRequest_MultipartUploadAbove20MBIsNotTruncated(t *testing.T) {
	body, contentType, image := buildT39ImagesMultipartBody(t, 21<<20)

	info, err := ParseGrokMediaRequestStrict(contentType, body)
	require.NoError(t, err)
	require.Len(t, info.Uploads, 1)
	require.Equal(t, len(image), len(info.Uploads[0].Data))
	require.True(t, bytes.Equal(image, info.Uploads[0].Data))
}

func TestParseGrokMediaRequestStrict_MultipartUploadOverPartLimitIsRejected(t *testing.T) {
	body, contentType, _ := buildT39ImagesMultipartBody(t, openAIImageMaxUploadPartSize+1)

	_, err := ParseGrokMediaRequestStrict(contentType, body)
	require.ErrorIs(t, err, ErrGrokMediaUploadPartTooLarge)
}

// V07-T39 / AC73: the OAuth upload diagnostic discloses content type and byte
// size only — never file names or the prompt.
func TestOpenAIImagesUploadPartDiagnostics_ContentTypeAndSizeOnly(t *testing.T) {
	parts := openAIImagesUploadPartDiagnostics([]OpenAIImagesUpload{
		{FieldName: "image", FileName: "secret-name.png", ContentType: "image/png", Data: make([]byte, 12)},
		{FieldName: "mask", FileName: "secret-mask.png", ContentType: "image/webp", Data: make([]byte, 34)},
	})
	require.Equal(t, []string{"image/png:12", "image/webp:34"}, parts)
	for _, part := range parts {
		require.NotContains(t, part, "secret")
		require.NotContains(t, part, "prompt")
	}
}
