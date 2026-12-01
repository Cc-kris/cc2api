package repository

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/stretchr/testify/require"
)

// newTestS3BackupStore wires an S3 client to handler through a per-instance,
// socketless RoundTripper so no loopback listener is bound.
func newTestS3BackupStore(t *testing.T, handler http.HandlerFunc) *S3BackupStore {
	t.Helper()
	const host = "backup-s3.invalid"
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Body != nil {
			defer req.Body.Close()
		}
		if req.URL.Scheme != "http" || req.URL.Host != host {
			return nil, fmt.Errorf("unexpected S3 fixture URL: %s", req.URL.Redacted())
		}
		if err := req.Context().Err(); err != nil {
			return nil, err
		}
		// Pass the body directly to the handler; buffering it here would hide
		// upload-source read errors from the handler's assertion.
		rec := httptest.NewRecorder()
		handler(rec, req)
		resp := rec.Result()
		resp.Request = req
		return resp, nil
	})
	client := s3.NewFromConfig(aws.Config{
		Region:      "test-region",
		Credentials: credentials.NewStaticCredentialsProvider("test-access", "test-secret", ""),
		HTTPClient:  &http.Client{Transport: transport},
	}, func(options *s3.Options) {
		options.BaseEndpoint = aws.String("http://" + host)
		options.UsePathStyle = true
		options.APIOptions = append(options.APIOptions, v4.SwapComputePayloadSHA256ForUnsignedPayloadMiddleware)
		options.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
	})
	return &S3BackupStore{client: client, bucket: "backup-bucket"}
}

func TestS3BackupStoreUploadPartStreamsAndHashes(t *testing.T) {
	payload := bytes.Repeat([]byte("backup-stream-"), 4096)
	wantDigest := sha256.Sum256(payload)
	var uploaded []byte
	store := newTestS3BackupStore(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPut, r.Method)
		require.Equal(t, "/backup-bucket/daily/database.sql.gz.part-00003", r.URL.Path)
		var err error
		uploaded, err = io.ReadAll(r.Body)
		require.NoError(t, err)
		w.WriteHeader(http.StatusOK)
	})

	size, digest, err := store.UploadPart(context.Background(), "daily/database.sql.gz", 3, bytes.NewReader(payload), "application/gzip")
	require.NoError(t, err)
	require.Equal(t, int64(len(payload)), size)
	require.Equal(t, hex.EncodeToString(wantDigest[:]), digest)
	require.Equal(t, payload, uploaded)
}

func TestS3BackupStoreDownloadPartUsesDeterministicPartKey(t *testing.T) {
	store := newTestS3BackupStore(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodGet, r.Method)
		require.Equal(t, "/backup-bucket/daily/database.sql.gz.part-00012", r.URL.Path)
		_, _ = io.WriteString(w, "part-data")
	})

	body, err := store.DownloadPart(context.Background(), "daily/database.sql.gz", 12)
	require.NoError(t, err)
	defer func() { _ = body.Close() }()
	data, err := io.ReadAll(body)
	require.NoError(t, err)
	require.Equal(t, "part-data", string(data))
}

func TestS3BackupStorePartRejectsInvalidNumberBeforeRequest(t *testing.T) {
	store := newTestS3BackupStore(t, func(http.ResponseWriter, *http.Request) {
		t.Fatal("invalid part number must not reach object storage")
	})

	_, _, err := store.UploadPart(context.Background(), "backup", 0, strings.NewReader("data"), "application/octet-stream")
	require.ErrorContains(t, err, "invalid backup part number")
	_, err = store.DownloadPart(context.Background(), "backup", -1)
	require.ErrorContains(t, err, "invalid backup part number")
}
