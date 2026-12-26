//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/config"
)

// fakeBackupRepo is an in-memory BackupRepository covering the manifest calls
// exercised by uploadManifested.
type fakeBackupRepo struct {
	mu     sync.Mutex
	parts  map[string][]BackupManifestPart
	status string
	total  int64
}

func newFakeBackupRepo() *fakeBackupRepo {
	return &fakeBackupRepo{parts: make(map[string][]BackupManifestPart)}
}

func (f *fakeBackupRepo) AcquireBackupLease(context.Context, string, string, time.Time) (bool, error) {
	return true, nil
}

func (f *fakeBackupRepo) RenewBackupLease(context.Context, string, string, time.Time) (bool, error) {
	return true, nil
}

func (f *fakeBackupRepo) ReleaseBackupLease(context.Context, string, string) error { return nil }

func (f *fakeBackupRepo) CreateBackupManifest(_ context.Context, m BackupManifest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status = m.Status
	return nil
}

func (f *fakeBackupRepo) UpdateBackupManifest(_ context.Context, _ string, status string, total int64, _ string, _ *string, _ *time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status = status
	f.total = total
	return nil
}

func (f *fakeBackupRepo) GetBackupManifest(context.Context, string) (*BackupManifest, error) {
	return nil, nil
}

func (f *fakeBackupRepo) UpsertBackupManifestPart(_ context.Context, part BackupManifestPart) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	parts := f.parts[part.BackupID]
	for i, existing := range parts {
		if existing.PartNo == part.PartNo {
			parts[i] = part
			f.parts[part.BackupID] = parts
			return nil
		}
	}
	f.parts[part.BackupID] = append(parts, part)
	return nil
}

func (f *fakeBackupRepo) ListBackupManifestParts(_ context.Context, backupID string) ([]BackupManifestPart, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	parts := make([]BackupManifestPart, len(f.parts[backupID]))
	copy(parts, f.parts[backupID])
	return parts, nil
}

// sizedMockObjectStore records the explicit length passed to UploadWithLength.
type sizedMockObjectStore struct {
	*mockObjectStore
	length       int64
	sizedUploads int
}

func (s *sizedMockObjectStore) UploadWithLength(ctx context.Context, key string, body io.Reader, contentType string, length int64) (int64, error) {
	s.length = length
	s.sizedUploads++
	return s.Upload(ctx, key, body, contentType)
}

func TestUploadManifestedUsesKnownLengthForAggregate(t *testing.T) {
	payload := bytes.Repeat([]byte("aggregate-payload-"), 256)
	store := &sizedMockObjectStore{mockObjectStore: newMockObjectStore()}
	repo := newFakeBackupRepo()
	svc := NewBackupService(nil, &config.Config{}, nil, nil, nil, repo)

	total, digest, err := svc.uploadManifested(context.Background(), store, "backup1", "daily/database.sql.gz", bytes.NewReader(payload))
	require.NoError(t, err)
	require.Equal(t, int64(len(payload)), total)
	require.NotEmpty(t, digest)
	require.Equal(t, 1, store.sizedUploads, "aggregate upload should stream with a known length")
	require.Equal(t, int64(len(payload)), store.length)
	require.Equal(t, payload, store.objects["daily/database.sql.gz"])
	require.Equal(t, "complete", repo.status)
	// P1-4: manifest part must persist the real S3 part object key, not the base key.
	require.Len(t, repo.parts["backup1"], 1)
	require.Equal(t, "daily/database.sql.gz.part-00001", repo.parts["backup1"][0].ObjectKey)
	require.Contains(t, store.objects, "daily/database.sql.gz.part-00001")
}
