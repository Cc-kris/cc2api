package service

import (
	"context"
	"errors"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// DefaultProxyExpiryWarnDays is the warning window used when a create request
// does not set expiry_warn_days. It matches the column default.
const DefaultProxyExpiryWarnDays = 7

var (
	ErrProxyFallbackModeInvalid     = infraerrors.BadRequest("PROXY_FALLBACK_MODE_INVALID", "fallback_mode must be none, proxy or direct")
	ErrProxyExpiryWarnDaysInvalid   = infraerrors.BadRequest("PROXY_EXPIRY_WARN_DAYS_INVALID", "expiry_warn_days must be between 0 and 365")
	ErrProxyBackupRequiresProxyMode = infraerrors.BadRequest("PROXY_BACKUP_REQUIRES_PROXY_MODE", "backup_proxy_id can only be set when fallback_mode is proxy")
	ErrProxyBackupIsSelf            = infraerrors.BadRequest("PROXY_BACKUP_IS_SELF", "backup_proxy_id must not reference the proxy itself")
	ErrProxyBackupCycle             = infraerrors.BadRequest("PROXY_BACKUP_CYCLE", "backup_proxy_id must not lead to a fallback cycle")
	ErrProxyBackupNotFound          = infraerrors.BadRequest("PROXY_BACKUP_NOT_FOUND", "backup_proxy_id does not reference an existing proxy")
)

// ProxyExpiryConfig holds the expiry and fallback settings stored on one proxy row.
type ProxyExpiryConfig struct {
	// ExpiresAt nil means the proxy never expires.
	ExpiresAt    *time.Time
	FallbackMode string
	// BackupProxyID is only meaningful when FallbackMode is ProxyFallbackModeProxy.
	BackupProxyID  *int64
	ExpiryWarnDays int
}

func isValidProxyFallbackMode(mode string) bool {
	switch mode {
	case ProxyFallbackModeNone, ProxyFallbackModeProxy, ProxyFallbackModeDirect:
		return true
	default:
		return false
	}
}

// resolveProxyExpiryConfig validates an effective expiry config for one proxy.
//
// selfID is the proxy being written, or 0 when creating. backupRequested reports
// whether the caller explicitly sent a non-null backup_proxy_id. Such a value is
// rejected unless the mode is proxy. A stored backup on a non-proxy mode is
// dropped silently, so switching the mode away from proxy clears it.
func resolveProxyExpiryConfig(ctx context.Context, repo ProxyRepository, selfID int64, cfg ProxyExpiryConfig, backupRequested bool) (ProxyExpiryConfig, error) {
	if !isValidProxyFallbackMode(cfg.FallbackMode) {
		return cfg, ErrProxyFallbackModeInvalid
	}
	if cfg.ExpiryWarnDays < 0 || cfg.ExpiryWarnDays > 365 {
		return cfg, ErrProxyExpiryWarnDaysInvalid
	}
	if cfg.FallbackMode != ProxyFallbackModeProxy {
		if backupRequested {
			return cfg, ErrProxyBackupRequiresProxyMode
		}
		cfg.BackupProxyID = nil
		return cfg, nil
	}
	if cfg.BackupProxyID == nil {
		return cfg, nil
	}
	if selfID != 0 && *cfg.BackupProxyID == selfID {
		return cfg, ErrProxyBackupIsSelf
	}
	// Check the whole proposed path, even beyond a currently usable backup.
	// Only repeats on this path are cycles; other proxies may share a target.
	visited := make(map[int64]struct{})
	if selfID != 0 {
		visited[selfID] = struct{}{}
	}
	for next := cfg.BackupProxyID; next != nil; {
		id := *next
		if _, seen := visited[id]; seen {
			return cfg, ErrProxyBackupCycle
		}
		visited[id] = struct{}{}
		backup, err := repo.GetByID(ctx, id)
		if errors.Is(err, ErrProxyNotFound) {
			return cfg, ErrProxyBackupNotFound
		}
		if err != nil {
			return cfg, err
		}
		next = backup.BackupProxyID
	}
	return cfg, nil
}
