package repository

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/stretchr/testify/require"
)

// Exercise the real SDK and HTTP transport with a seekable on-disk payload.
func TestS3BackupAggregateFileRetries(t *testing.T) {
	for _, mode := range []string{"503", "connection reset", "permanent", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			payload := bytes.Repeat([]byte("backup-retry-payload-"), 8192)
			var attempts atomic.Int32
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempt := attempts.Add(1)
				if r.ContentLength != int64(len(payload)) {
					t.Errorf("attempt %d length=%d want=%d", attempt, r.ContentLength, len(payload))
				}
				if mode == "connection reset" && attempt == 1 {
					prefix := make([]byte, 1024)
					_, err := io.ReadFull(r.Body, prefix)
					if err != nil || !bytes.Equal(prefix, payload[:1024]) {
						t.Errorf("first partial body: %v", err)
					}
					hj, ok := w.(http.Hijacker)
					if !ok {
						t.Error("response writer does not implement http.Hijacker")
						return
					}
					conn, _, err := hj.Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					_ = conn.Close()
					return
				}
				data, err := io.ReadAll(r.Body)
				if err != nil || !bytes.Equal(data, payload) {
					t.Errorf("attempt %d body mismatch: %v", attempt, err)
				}
				if mode == "cancel" {
					cancel()
				}
				if mode == "permanent" || mode == "cancel" || attempt == 1 {
					w.Header().Set("Content-Type", "application/xml")
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = io.WriteString(w, "<Error><Code>ServiceUnavailable</Code><Message>temporary fixture error</Message></Error>")
					return
				}
				w.Header().Set("ETag", "\"fixture-etag\"")
				w.WriteHeader(http.StatusOK)
			}))
			defer server.Close()
			client := s3.NewFromConfig(aws.Config{
				Region: "test-region", Credentials: credentials.NewStaticCredentialsProvider("fixture-access", "fixture-secret", ""),
				Retryer: func() aws.Retryer {
					return retry.NewStandard(func(o *retry.StandardOptions) {
						o.MaxAttempts = 2
						o.Backoff = retry.BackoffDelayerFunc(func(int, error) (time.Duration, error) { return 0, nil })
					})
				},
			}, func(o *s3.Options) {
				o.BaseEndpoint = aws.String(server.URL)
				o.UsePathStyle = true
				o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
				o.APIOptions = append(o.APIOptions, v4.SwapComputePayloadSHA256ForUnsignedPayloadMiddleware)
			})
			file, err := os.CreateTemp(t.TempDir(), "aggregate-*.gz")
			require.NoError(t, err)
			defer func() { _ = file.Close() }()
			_, err = file.Write(payload)
			require.NoError(t, err)
			_, err = file.Seek(0, io.SeekStart)
			require.NoError(t, err)
			store := &S3BackupStore{client: client, bucket: "backup-bucket"}
			size, err := store.UploadWithLength(ctx, "backup.gz", file, "application/gzip", int64(len(payload)))
			switch mode {
			case "permanent":
				require.Error(t, err)
				require.EqualValues(t, 2, attempts.Load())
				require.NotContains(t, err.Error(), "not seekable")
			case "cancel":
				require.Error(t, err)
				require.True(t, errors.Is(err, context.Canceled))
				require.EqualValues(t, 1, attempts.Load())
			default:
				require.NoError(t, err)
				require.EqualValues(t, 2, attempts.Load())
				require.Equal(t, int64(len(payload)), size)
			}
		})
	}
}
