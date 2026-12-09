package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"sort"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
)

// Keep the concrete file's Seek method visible to the object-store SDK.
// The interface also permits deterministic disk-error tests without global hooks.
type backupAggregateFile interface {
	io.ReadWriteSeeker
	io.Closer
	Name() string
}

type backupAggregateFileFactory func() (backupAggregateFile, error)

func newBackupAggregateFile() (backupAggregateFile, error) {
	// CreateTemp creates the file with 0600 permissions. No database contents
	// enter the filename; TMPDIR may be configured on a sufficiently large disk.
	return os.CreateTemp("", "sub2api-backup-aggregate-*.gz")
}

func removeBackupAggregateFile(file backupAggregateFile) {
	name := file.Name()
	if err := file.Close(); err != nil {
		logger.LegacyPrintf("service.backup", "[Backup] close aggregate temporary file: %v", err)
	}
	if err := os.Remove(name); err != nil && !os.IsNotExist(err) {
		logger.LegacyPrintf("service.backup", "[Backup] remove aggregate temporary file: %v", err)
	}
}

type backupContextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r backupContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

// materializeBackupAggregate uses one download at a time and a fixed 128KiB
// copy buffer. A temporary file makes retries replayable without holding the
// aggregate in memory. All error paths remove the partial file.
func materializeBackupAggregate(ctx context.Context, store BackupObjectStore, key string, parts []BackupManifestPart, expectedParts int, total int64, digest string, create backupAggregateFileFactory) (result backupAggregateFile, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(parts) != expectedParts {
		return nil, fmt.Errorf("aggregate part count mismatch: got %d, want %d", len(parts), expectedParts)
	}
	parts = append([]BackupManifestPart(nil), parts...)
	sort.Slice(parts, func(i, j int) bool { return parts[i].PartNo < parts[j].PartNo })
	var manifestSize int64
	for i, part := range parts {
		if part.PartNo != i+1 || part.Status != "complete" || part.SizeBytes <= 0 || part.SizeBytes > BackupPartSizeBytes {
			return nil, fmt.Errorf("invalid aggregate part %d: number=%d status=%s size=%d", i+1, part.PartNo, part.Status, part.SizeBytes)
		}
		manifestSize += part.SizeBytes
	}
	if manifestSize != total {
		return nil, fmt.Errorf("aggregate manifest size mismatch: got %d, want %d", manifestSize, total)
	}
	file, err := create()
	if err != nil {
		return nil, fmt.Errorf("create aggregate temporary file: %w", err)
	}
	defer func() {
		if result == nil {
			removeBackupAggregateFile(file)
		}
	}()
	hash := sha256.New()
	buffer := make([]byte, 128<<10)
	for _, part := range parts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		body, err := store.DownloadPart(ctx, key, part.PartNo)
		if err != nil {
			return nil, fmt.Errorf("download aggregate part %d: %w", part.PartNo, err)
		}
		partHash := sha256.New()
		// Read at most expected size+1, so an overlong/corrupt object cannot fill
		// the disk before its manifest size is checked.
		n, copyErr := io.CopyBuffer(io.MultiWriter(file, hash, partHash), io.LimitReader(backupContextReader{ctx, body}, part.SizeBytes+1), buffer)
		closeErr := body.Close()
		if copyErr != nil {
			return nil, fmt.Errorf("write aggregate temporary file from part %d: %w", part.PartNo, copyErr)
		}
		if closeErr != nil {
			return nil, fmt.Errorf("close aggregate part %d: %w", part.PartNo, closeErr)
		}
		if n != part.SizeBytes {
			return nil, fmt.Errorf("aggregate part %d size mismatch: got %d, want %d", part.PartNo, n, part.SizeBytes)
		}
		if part.SHA256 != "" && part.SHA256 != hex.EncodeToString(partHash.Sum(nil)) {
			return nil, fmt.Errorf("aggregate part %d SHA256 mismatch", part.PartNo)
		}
	}
	if hex.EncodeToString(hash.Sum(nil)) != digest {
		return nil, fmt.Errorf("aggregate SHA256 mismatch")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("rewind aggregate temporary file: %w", err)
	}
	return file, nil
}
