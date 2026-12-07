package repository

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/Wei-Shaw/sub2api/internal/pkg/servertiming"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// S3BackupStore implements service.BackupObjectStore using AWS S3 compatible storage
type S3BackupStore struct {
	client *s3.Client
	bucket string
}

// NewS3BackupStoreFactory returns a BackupObjectStoreFactory that creates S3-backed stores
func NewS3BackupStoreFactory() service.BackupObjectStoreFactory {
	return func(ctx context.Context, cfg *service.BackupS3Config) (service.BackupObjectStore, error) {
		client, err := newS3Client(ctx, s3ClientParams{
			Endpoint:        cfg.Endpoint,
			Region:          cfg.Region,
			AccessKeyID:     cfg.AccessKeyID,
			SecretAccessKey: cfg.SecretAccessKey,
			ForcePathStyle:  cfg.ForcePathStyle,
		})
		if err != nil {
			return nil, err
		}

		return &S3BackupStore{client: client, bucket: cfg.Bucket}, nil
	}
}

func (s *S3BackupStore) Upload(ctx context.Context, key string, body io.Reader, contentType string) (int64, error) {
	// 读取全部内容以获取大小（S3 PutObject 需要知道内容长度）
	// 注意：阿里云 OSS 不兼容 s3manager 分片上传的签名方式，因此使用 PutObject
	data, err := io.ReadAll(body)
	if err != nil {
		return 0, fmt.Errorf("read body: %w", err)
	}

	finish := servertiming.ObserveDependency(ctx, "s3")
	_, err = s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:      &s.bucket,
		Key:         &key,
		Body:        bytes.NewReader(data),
		ContentType: &contentType,
	})
	finish()
	if err != nil {
		return 0, fmt.Errorf("S3 PutObject: %w", err)
	}
	return int64(len(data)), nil
}

// backupPartObjectKey stores parts as independent objects instead of relying
// on provider-specific multipart-upload signing. This works with AWS S3,
// Cloudflare R2 and OSS-compatible endpoints alike, while allowing a failed
// part to be retried without rewriting the completed parts.
func backupPartObjectKey(key string, partNo int) string {
	return fmt.Sprintf("%s.part-%05d", key, partNo)
}

// maxBackupPartBytes bounds the amount of memory a single backup part may
// occupy when its length cannot be determined upfront. It matches the part
// size used by the backup service (64MB).
const maxBackupPartBytes = 64 << 20

func (s *S3BackupStore) UploadPart(ctx context.Context, key string, partNo int, body io.Reader, contentType string) (int64, string, error) {
	if partNo <= 0 {
		return 0, "", fmt.Errorf("invalid backup part number: %d", partNo)
	}
	payload := body
	length, known := knownBodyLength(body)
	if !known {
		// The length is unknown, so the payload has to be materialized before
		// it can be uploaded with an explicit Content-Length header. The part
		// size is bounded, so this stays within the memory budget.
		data, err := io.ReadAll(io.LimitReader(body, maxBackupPartBytes+1))
		if err != nil {
			return 0, "", fmt.Errorf("read backup part %d: %w", partNo, err)
		}
		if int64(len(data)) > maxBackupPartBytes {
			return 0, "", fmt.Errorf("backup part %d exceeds %d bytes", partNo, int64(maxBackupPartBytes))
		}
		payload = bytes.NewReader(data)
		length = int64(len(data))
	}
	digest := sha256.New()
	counting := &countingHashReader{reader: payload, hash: digest}
	partKey := backupPartObjectKey(key, partNo)
	input := &s3.PutObjectInput{
		Bucket:      &s.bucket,
		Key:         &partKey,
		Body:        counting,
		ContentType: &contentType,
		// S3-compatible endpoints such as Cloudflare R2 reject payloads that
		// do not carry an explicit Content-Length header (411
		// MissingContentLength). The AWS SDK only derives the length from
		// seekable payloads, so state it explicitly.
		ContentLength: aws.Int64(length),
	}
	_, err := s.client.PutObject(ctx, input)
	if err != nil {
		return 0, "", fmt.Errorf("S3 PutObject part %d: %w", partNo, err)
	}
	return counting.n, hex.EncodeToString(digest.Sum(nil)), nil
}

// UploadWithLength uploads a payload whose total length is already known.
// It streams the body instead of buffering it, which keeps the aggregated
// backup object (~450MB) out of the process heap.
func (s *S3BackupStore) UploadWithLength(ctx context.Context, key string, body io.Reader, contentType string, length int64) (int64, error) {
	if length < 0 {
		return 0, fmt.Errorf("invalid upload length: %d", length)
	}
	_, err := s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:        &s.bucket,
		Key:           &key,
		Body:          body,
		ContentType:   &contentType,
		ContentLength: aws.Int64(length),
	})
	if err != nil {
		return 0, fmt.Errorf("S3 PutObject: %w", err)
	}
	return length, nil
}

// knownBodyLength reports the number of bytes still available in body when it
// can be determined without consuming or buffering it.
func knownBodyLength(body io.Reader) (int64, bool) {
	if body == nil {
		return 0, false
	}
	if l, ok := body.(interface{ Len() int }); ok {
		return int64(l.Len()), true
	}
	seeker, ok := body.(io.Seeker)
	if !ok {
		return 0, false
	}
	current, err := seeker.Seek(0, io.SeekCurrent)
	if err != nil {
		return 0, false
	}
	end, err := seeker.Seek(0, io.SeekEnd)
	if err != nil {
		return 0, false
	}
	if _, err := seeker.Seek(current, io.SeekStart); err != nil {
		return 0, false
	}
	return end - current, true
}

func (s *S3BackupStore) DownloadPart(ctx context.Context, key string, partNo int) (io.ReadCloser, error) {
	if partNo <= 0 {
		return nil, fmt.Errorf("invalid backup part number: %d", partNo)
	}
	partKey := backupPartObjectKey(key, partNo)
	result, err := s.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.bucket, Key: &partKey})
	if err != nil {
		return nil, fmt.Errorf("S3 GetObject part %d: %w", partNo, err)
	}
	return result.Body, nil
}

type countingHashReader struct {
	reader io.Reader
	hash   io.Writer
	n      int64
}

func (r *countingHashReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	if n > 0 {
		if _, hashErr := r.hash.Write(p[:n]); hashErr != nil {
			return n, hashErr
		}
		r.n += int64(n)
	}
	return n, err
}

// Seek forwards to the wrapped reader so the AWS SDK can still derive the
// payload length and rewind the body between retry attempts. The hash and
// byte counter are intentionally untouched: they describe the bytes that were
// actually streamed to the object store.
func (r *countingHashReader) Seek(offset int64, whence int) (int64, error) {
	seeker, ok := r.reader.(io.Seeker)
	if !ok {
		return 0, fmt.Errorf("backup part body is not seekable")
	}
	return seeker.Seek(offset, whence)
}

func (s *S3BackupStore) Download(ctx context.Context, key string) (io.ReadCloser, error) {
	finish := servertiming.ObserveDependency(ctx, "s3")
	result, err := s.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: &s.bucket,
		Key:    &key,
	})
	finish()
	if err != nil {
		return nil, fmt.Errorf("S3 GetObject: %w", err)
	}
	return result.Body, nil
}

func (s *S3BackupStore) Delete(ctx context.Context, key string) error {
	finish := servertiming.ObserveDependency(ctx, "s3")
	_, err := s.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: &s.bucket,
		Key:    &key,
	})
	finish()
	return err
}

// safePresignFilename derives a safe Content-Disposition attachment basename from an S3 object key.
func safePresignFilename(key string) string {
	base := path.Base(strings.TrimSpace(key))
	base = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '"' || r == '\\' {
			return -1
		}
		return r
	}, base)
	if base == "" || base == "." || base == "/" {
		return "backup"
	}
	return base
}

func (s *S3BackupStore) PresignURL(ctx context.Context, key string, expiry time.Duration) (string, error) {
	presignClient := s3.NewPresignClient(s.client)
	// 强制 attachment disposition：浏览器同页导航该 URL 时直接触发下载而非渲染，
	// 前端无需依赖会被弹窗拦截的新标签页。
	disposition := fmt.Sprintf("attachment; filename=%q", safePresignFilename(key))
	result, err := presignClient.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket:                     &s.bucket,
		Key:                        &key,
		ResponseContentDisposition: &disposition,
	}, s3.WithPresignExpires(expiry))
	if err != nil {
		return "", fmt.Errorf("presign url: %w", err)
	}
	return result.URL, nil
}

func (s *S3BackupStore) HeadBucket(ctx context.Context) error {
	finish := servertiming.ObserveDependency(ctx, "s3")
	_, err := s.client.HeadBucket(ctx, &s3.HeadBucketInput{
		Bucket: &s.bucket,
	})
	finish()
	if err != nil {
		return fmt.Errorf("S3 HeadBucket failed: %w", err)
	}
	return nil
}
