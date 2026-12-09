//go:build unit

package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func aggregateDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

type checkedAggregateStore struct {
	*mockObjectStore
	t      *testing.T
	name   string
	err    error
	cancel context.CancelFunc
}

func (s *checkedAggregateStore) UploadWithLength(ctx context.Context, key string, body io.Reader, ct string, length int64) (int64, error) {
	file, ok := body.(*os.File)
	require.True(s.t, ok, "SDK must receive a concrete seekable file")
	s.name = file.Name()
	info, err := file.Stat()
	require.NoError(s.t, err)
	require.Equal(s.t, os.FileMode(0600), info.Mode().Perm())
	first, err := io.ReadAll(file)
	require.NoError(s.t, err)
	_, err = file.Seek(0, io.SeekStart)
	require.NoError(s.t, err)
	second, err := io.ReadAll(file)
	require.NoError(s.t, err)
	require.Equal(s.t, first, second)
	require.Len(s.t, second, int(length))
	if s.cancel != nil {
		s.cancel()
		return 0, ctx.Err()
	}
	if s.err != nil {
		return 0, s.err
	}
	return s.Upload(ctx, key, bytes.NewReader(second), ct)
}

type contextCheckedBackupRepo struct {
	*fakeBackupRepo
}

func (r contextCheckedBackupRepo) UpdateBackupManifest(ctx context.Context, id, status string, total int64, digest string, message *string, at *time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return r.fakeBackupRepo.UpdateBackupManifest(ctx, id, status, total, digest, message, at)
}

func TestUploadManifestedAggregateFileCleanup(t *testing.T) {
	for _, mode := range []string{"success", "upload failure", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			store := &checkedAggregateStore{mockObjectStore: newMockObjectStore(), t: t}
			if mode == "upload failure" {
				store.err = errors.New("permanent upload failure")
			}
			if mode == "cancel" {
				store.cancel = cancel
			}
			repo := newFakeBackupRepo()
			svc := NewBackupService(nil, &config.Config{}, nil, nil, nil, contextCheckedBackupRepo{repo})
			payload := []byte("temporary-file-backup")
			total, digest, err := svc.uploadManifested(ctx, store, "backup1", "backup.gz", bytes.NewReader(payload))
			require.Equal(t, int64(len(payload)), total)
			require.Equal(t, aggregateDigest(payload), digest)
			if mode == "success" {
				require.NoError(t, err)
				require.Equal(t, "complete", repo.status)
			} else {
				require.Error(t, err)
				require.Equal(t, "failed", repo.status)
			}
			require.NotEmpty(t, store.name)
			_, statErr := os.Stat(store.name)
			require.True(t, os.IsNotExist(statErr), "temporary aggregate must be removed")
		})
	}
}

type brokenAggregateFile struct {
	*os.File
	writeErr, seekErr error
}

func (f brokenAggregateFile) Write(p []byte) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	return f.File.Write(p)
}
func (f brokenAggregateFile) Seek(n int64, w int) (int64, error) {
	if f.seekErr != nil {
		return 0, f.seekErr
	}
	return f.File.Seek(n, w)
}

type trackedAggregateReader struct {
	io.Reader
	close func()
}

func (r trackedAggregateReader) Close() error { r.close(); return nil }

type downloadCheckedStore struct {
	*mockObjectStore
	active, maxActive              int
	readErr, closeErr, downloadErr error
	cancel                         context.CancelFunc
}

func (s *downloadCheckedStore) DownloadPart(ctx context.Context, key string, n int) (io.ReadCloser, error) {
	if s.downloadErr != nil {
		return nil, s.downloadErr
	}
	body, err := s.mockObjectStore.DownloadPart(ctx, key, n)
	if err != nil {
		return nil, err
	}
	s.active++
	if s.active > s.maxActive {
		s.maxActive = s.active
	}
	var reader io.Reader = body
	if s.readErr != nil {
		reader = aggregateErrorReader{s.readErr}
	}
	if s.cancel != nil {
		s.cancel()
	}
	return &aggregateDownloadCloser{Reader: reader, close: func() error { s.active--; _ = body.Close(); return s.closeErr }}, nil
}

type aggregateErrorReader struct{ err error }

func (r aggregateErrorReader) Read([]byte) (int, error) { return 0, r.err }

type aggregateDownloadCloser struct {
	io.Reader
	close func() error
}

func (r *aggregateDownloadCloser) Close() error { return r.close() }

func TestMaterializeBackupAggregate(t *testing.T) {
	for _, mode := range []string{"success", "unsorted", "part digest", "total digest", "short", "long", "missing", "incomplete", "create", "disk full", "seek", "read", "close", "download", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			store := &downloadCheckedStore{mockObjectStore: newMockObjectStore()}
			a, b := []byte("part-one"), []byte("part-two")
			store.objects["key.part-00001"] = a
			store.objects["key.part-00002"] = b
			parts := []BackupManifestPart{{PartNo: 1, Status: "complete", SizeBytes: int64(len(a)), SHA256: aggregateDigest(a)}, {PartNo: 2, Status: "complete", SizeBytes: int64(len(b)), SHA256: aggregateDigest(b)}}
			payload := append(append([]byte{}, a...), b...)
			digest := aggregateDigest(payload)
			switch mode {
			case "unsorted":
				parts[0], parts[1] = parts[1], parts[0]
			case "part digest":
				parts[1].SHA256 = "wrong"
			case "total digest":
				digest = "wrong"
			case "short":
				store.objects["key.part-00002"] = b[:2]
			case "long":
				store.objects["key.part-00002"] = append(append([]byte{}, b...), 1)
			case "missing":
				parts = parts[:1]
			case "incomplete":
				parts[1].Status = "failed"
			case "read":
				store.readErr = io.ErrUnexpectedEOF
			case "close":
				store.closeErr = errors.New("close failed")
			case "download":
				store.downloadErr = errors.New("download failed")
			case "cancel":
				store.cancel = cancel
			}
			dir := t.TempDir()
			name := filepath.Join(dir, "aggregate.gz")
			create := func() (backupAggregateFile, error) {
				if mode == "create" {
					return nil, syscall.EACCES
				}
				f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
				if err != nil {
					return nil, err
				}
				if mode == "disk full" {
					return brokenAggregateFile{File: f, writeErr: syscall.ENOSPC}, nil
				}
				if mode == "seek" {
					return brokenAggregateFile{File: f, seekErr: errors.New("seek failed")}, nil
				}
				return f, nil
			}
			file, err := materializeBackupAggregate(ctx, store, "key", parts, 2, int64(len(payload)), digest, create)
			if mode == "success" || mode == "unsorted" {
				require.NoError(t, err)
				data, e := io.ReadAll(file)
				require.NoError(t, e)
				require.Equal(t, payload, data)
				removeBackupAggregateFile(file)
			} else {
				require.Error(t, err)
				require.Nil(t, file)
				if mode == "disk full" {
					require.ErrorIs(t, err, syscall.ENOSPC)
				}
				if mode == "cancel" {
					require.ErrorIs(t, err, context.Canceled)
				}
			}
			require.Zero(t, store.active)
			require.LessOrEqual(t, store.maxActive, 1)
			_, statErr := os.Stat(name)
			require.True(t, os.IsNotExist(statErr), "partial temporary file leaked")
		})
	}
}
