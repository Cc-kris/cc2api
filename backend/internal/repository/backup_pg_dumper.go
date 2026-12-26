package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// PgDumper implements service.DBDumper using pg_dump/psql serialized with the
// PostgreSQL migration advisory lock on a dedicated *sql.Conn.
type PgDumper struct {
	cfg            *config.DatabaseConfig
	db             *sql.DB
	commandContext func(context.Context, string, ...string) *exec.Cmd
}

// NewPgDumper creates a new PgDumper.
func NewPgDumper(cfg *config.Config, db *sql.DB) service.DBDumper {
	return &PgDumper{
		cfg:            &cfg.Database,
		db:             db,
		commandContext: exec.CommandContext,
	}
}

func (d *PgDumper) acquireBackupMigrationLock(ctx context.Context) (func() error, error) {
	release, err := AcquireMigrationAdvisoryLock(ctx, d.db)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return nil, infraerrors.Conflict(
				"BACKUP_MIGRATION_LOCK_CONFLICT",
				"database migration advisory lock is held by another operation; retry later",
			).WithCause(err)
		}
		return nil, fmt.Errorf("acquire backup migration lock: %w", err)
	}
	return func() error {
		if releaseErr := release(); releaseErr != nil {
			return fmt.Errorf("release backup migration lock: %w", releaseErr)
		}
		return nil
	}, nil
}

// Dump executes pg_dump and returns a streaming reader of the output.
// The migration advisory lock is held on a dedicated *sql.Conn until Close().
func (d *PgDumper) Dump(ctx context.Context) (io.ReadCloser, error) {
	releaseLock, err := d.acquireBackupMigrationLock(ctx)
	if err != nil {
		return nil, err
	}

	args := []string{
		"-h", d.cfg.Host,
		"-p", fmt.Sprintf("%d", d.cfg.Port),
		"-U", d.cfg.User,
		"-d", d.cfg.DBName,
		"--no-owner",
		"--no-acl",
		"--clean",
		"--if-exists",
	}

	commandContext := d.commandContext
	if commandContext == nil {
		commandContext = exec.CommandContext
	}
	cmd := commandContext(ctx, "pg_dump", args...)
	if d.cfg.Password != "" {
		cmd.Env = append(cmd.Environ(), "PGPASSWORD="+d.cfg.Password)
	}
	if d.cfg.SSLMode != "" {
		cmd.Env = append(cmd.Environ(), "PGSSLMODE="+d.cfg.SSLMode)
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, errors.Join(fmt.Errorf("create stdout pipe: %w", err), releaseLock())
	}

	if err := cmd.Start(); err != nil {
		_ = stdout.Close()
		return nil, errors.Join(fmt.Errorf("start pg_dump: %w", err), releaseLock())
	}

	// 返回一个 ReadCloser：读 stdout，关闭时等待进程退出并在同一连接释放 advisory lock
	return &cmdReadCloser{ReadCloser: stdout, cmd: cmd, release: releaseLock}, nil
}

// Restore executes psql to restore from a streaming reader while holding the
// migration advisory lock on a dedicated *sql.Conn.
func (d *PgDumper) Restore(ctx context.Context, data io.Reader) (retErr error) {
	releaseLock, err := d.acquireBackupMigrationLock(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if releaseErr := releaseLock(); releaseErr != nil {
			retErr = errors.Join(retErr, releaseErr)
		}
	}()

	args := []string{
		"-h", d.cfg.Host,
		"-p", fmt.Sprintf("%d", d.cfg.Port),
		"-U", d.cfg.User,
		"-d", d.cfg.DBName,
		"--single-transaction",
	}

	commandContext := d.commandContext
	if commandContext == nil {
		commandContext = exec.CommandContext
	}
	cmd := commandContext(ctx, "psql", args...)
	if d.cfg.Password != "" {
		cmd.Env = append(cmd.Environ(), "PGPASSWORD="+d.cfg.Password)
	}
	if d.cfg.SSLMode != "" {
		cmd.Env = append(cmd.Environ(), "PGSSLMODE="+d.cfg.SSLMode)
	}

	cmd.Stdin = data

	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, string(output))
	}
	return nil
}

// cmdReadCloser wraps a command stdout pipe, waits for the process on Close,
// and releases the migration advisory lock idempotently.
type cmdReadCloser struct {
	io.ReadCloser
	cmd       *exec.Cmd
	release   func() error
	closeOnce sync.Once
	closeErr  error
}

func (c *cmdReadCloser) Close() error {
	c.closeOnce.Do(func() {
		var closeErrs []error
		if err := c.ReadCloser.Close(); err != nil {
			closeErrs = append(closeErrs, fmt.Errorf("close pg_dump stdout: %w", err))
		}
		if err := c.cmd.Wait(); err != nil {
			closeErrs = append(closeErrs, fmt.Errorf("pg_dump exited with error: %w", err))
		}
		if c.release != nil {
			if err := c.release(); err != nil {
				closeErrs = append(closeErrs, err)
			}
		}
		c.closeErr = errors.Join(closeErrs...)
	})
	return c.closeErr
}
