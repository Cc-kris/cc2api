package repository

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func newTestImageStorageConfig(endpoint, publicBaseURL string, presignHours int) *config.ImageStorageConfig {
	return &config.ImageStorageConfig{
		Endpoint:        endpoint,
		Region:          "us-east-1",
		Bucket:          "image-bucket",
		AccessKeyID:     "test-access-key",
		SecretAccessKey: "test-secret-key",
		ForcePathStyle:  true,
		PublicBaseURL:   publicBaseURL,
		PresignExpiry:   presignHours,
	}
}

// TestImageStorageS3SavePublicBaseURL exercises PutObject against a local
// httptest endpoint and verifies the returned URL is the configured public
// direct link (no presigning).
func TestImageStorageS3SavePublicBaseURL(t *testing.T) {
	var gotMethod, gotPath, gotContentType, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.EscapedPath()
		gotContentType = r.Header.Get("Content-Type")
		body, _ := io.ReadAll(r.Body)
		gotBody = string(body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	store, err := NewS3ImageStorage(context.Background(), newTestImageStorageConfig(srv.URL, "https://cdn.example.test/", 1))
	require.NoError(t, err)

	url, err := store.Save(context.Background(), "images/imgtask_abc-0.png", "image/png", []byte("png-bytes"))
	require.NoError(t, err)

	require.Equal(t, "https://cdn.example.test/images/imgtask_abc-0.png", url)
	require.Equal(t, http.MethodPut, gotMethod)
	require.Equal(t, "/image-bucket/images/imgtask_abc-0.png", gotPath)
	require.Contains(t, gotContentType, "image/png")
	require.Equal(t, "png-bytes", gotBody)
}

// TestImageStorageS3SavePresignedURL verifies the fallback to a presigned GET
// URL when public_base_url is empty, including the configured expiry.
func TestImageStorageS3SavePresignedURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	store, err := NewS3ImageStorage(context.Background(), newTestImageStorageConfig(srv.URL, "", 2))
	require.NoError(t, err)

	url, err := store.Save(context.Background(), "images/imgtask_xyz-0.jpg", "image/jpeg", []byte("jpeg-bytes"))
	require.NoError(t, err)

	require.True(t, strings.HasPrefix(url, srv.URL+"/image-bucket/images/imgtask_xyz-0.jpg?"), url)
	require.Contains(t, url, "X-Amz-Signature=")
	require.Contains(t, url, "X-Amz-Expires=7200")
}

// TestImageStorageS3PresignExpiryDefaults verifies a zero presign expiry falls
// back to 24 hours instead of producing an already-expired link.
func TestImageStorageS3PresignExpiryDefaults(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	store, err := NewS3ImageStorage(context.Background(), newTestImageStorageConfig(srv.URL, "", 0))
	require.NoError(t, err)

	url, err := store.Save(context.Background(), "images/imgtask_default-0.png", "image/png", []byte("bytes"))
	require.NoError(t, err)
	require.Contains(t, url, "X-Amz-Expires=86400")
}

// TestImageStorageS3SavePropagatesPutError verifies upload failures surface to
// the caller so the task service can mark the task failed.
func TestImageStorageS3SavePropagatesPutError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`<Error><Code>AccessDenied</Code></Error>`))
	}))
	defer srv.Close()

	store, err := NewS3ImageStorage(context.Background(), newTestImageStorageConfig(srv.URL, "https://cdn.example.test", 1))
	require.NoError(t, err)

	_, err = store.Save(context.Background(), "images/imgtask_err-0.png", "image/png", []byte("bytes"))
	require.ErrorContains(t, err, "S3 PutObject")
}
