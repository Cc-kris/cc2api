package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/robfig/cron/v3"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
)

const (
	settingKeyBackupS3Config = "backup_s3_config"
	settingKeyBackupSchedule = "backup_schedule"
	settingKeyBackupRecords  = "backup_records"

	BackupPartSizeBytes = 64 << 20
)

var (
	ErrBackupS3NotConfigured  = infraerrors.BadRequest("BACKUP_S3_NOT_CONFIGURED", "backup S3 storage is not configured")
	ErrBackupNotFound         = infraerrors.NotFound("BACKUP_NOT_FOUND", "backup record not found")
	ErrBackupInProgress       = infraerrors.Conflict("BACKUP_IN_PROGRESS", "a backup is already in progress")
	ErrRestoreInProgress      = infraerrors.Conflict("RESTORE_IN_PROGRESS", "a restore is already in progress")
	ErrBackupRecordsCorrupt   = infraerrors.InternalServer("BACKUP_RECORDS_CORRUPT", "backup records data is corrupted")
	ErrBackupS3ConfigCorrupt  = infraerrors.InternalServer("BACKUP_S3_CONFIG_CORRUPT", "backup S3 config data is corrupted")
	ErrBackupArchiveProtected = infraerrors.Conflict("BACKUP_ARCHIVE_PROTECTED", "explicit confirmation is required to delete an archived backup")

	// ErrSecretEncryptionKeyNotConfigured is returned when an S3 SecretAccessKey
	// would be encrypted with an auto-generated (ephemeral) key. That key is
	// regenerated on every process start, so the persisted ciphertext becomes
	// undecryptable after a restart/upgrade ("cipher: message authentication
	// failed"), silently breaking S3 backup (#4524). Mirrors the existing guards
	// for payments (payment.ProvideEncryptionKey) and TOTP enablement, which
	// likewise refuse to depend on an auto-generated key.
	ErrSecretEncryptionKeyNotConfigured = infraerrors.BadRequest(
		"SECRET_ENCRYPTION_KEY_NOT_CONFIGURED",
		"cannot store the S3 secret access key: no fixed secret encryption key is configured, so the auto-generated key would change on every restart and make the stored secret undecryptable after a restart or upgrade. Set a fixed TOTP_ENCRYPTION_KEY (e.g. generate one with `openssl rand -hex 32`) and try again",
	)
)

// ─── 接口定义 ───

// DBDumper abstracts database dump/restore operations
type DBDumper interface {
	Dump(ctx context.Context) (io.ReadCloser, error)
	Restore(ctx context.Context, data io.Reader) error
}

// BackupObjectStore abstracts object storage for backup files
type BackupObjectStore interface {
	Upload(ctx context.Context, key string, body io.Reader, contentType string) (sizeBytes int64, err error)
	// UploadPart streams one backup part to an independent object and returns
	// the persisted byte count and SHA-256 digest. Implementations must not
	// buffer the complete part in memory.
	UploadPart(ctx context.Context, key string, partNo int, body io.Reader, contentType string) (sizeBytes int64, sha256 string, err error)
	Download(ctx context.Context, key string) (io.ReadCloser, error)
	// DownloadPart opens one previously uploaded backup part. Missing parts
	// are reported using the underlying object-store not-found error.
	DownloadPart(ctx context.Context, key string, partNo int) (io.ReadCloser, error)
	Delete(ctx context.Context, key string) error
	PresignURL(ctx context.Context, key string, expiry time.Duration) (string, error)
	HeadBucket(ctx context.Context) error
}

// BackupObjectStoreFactory creates an object store from S3 config
type BackupObjectStoreFactory func(ctx context.Context, cfg *BackupS3Config) (BackupObjectStore, error)

// sizedBackupObjectStore is an optional extension implemented by object stores
// that can upload a payload whose total length is already known. It lets the
// aggregated backup object be streamed instead of being buffered in memory.
type sizedBackupObjectStore interface {
	UploadWithLength(ctx context.Context, key string, body io.Reader, contentType string, length int64) (int64, error)
}

// ─── 数据模型 ───

// BackupS3Config S3 兼容存储配置（支持 Cloudflare R2）
type BackupS3Config struct {
	Endpoint        string `json:"endpoint"` // e.g. https://<account_id>.r2.cloudflarestorage.com
	Region          string `json:"region"`   // R2 用 "auto"
	Bucket          string `json:"bucket"`
	AccessKeyID     string `json:"access_key_id"`
	SecretAccessKey string `json:"secret_access_key,omitempty"` //nolint:revive // field name follows AWS convention
	Prefix          string `json:"prefix"`                      // S3 key 前缀，如 "backups/"
	ForcePathStyle  bool   `json:"force_path_style"`
}

// IsConfigured 检查必要字段是否已配置
func (c *BackupS3Config) IsConfigured() bool {
	return c.Bucket != "" && c.AccessKeyID != "" && c.SecretAccessKey != ""
}

// BackupScheduleConfig 定时备份配置
type BackupScheduleConfig struct {
	Enabled        bool                        `json:"enabled"`
	CronExpr       string                      `json:"cron_expr"`    // cron 表达式，如 "0 2 * * *" 每天凌晨2点
	RetainDays     int                         `json:"retain_days"`  // 备份文件过期天数，默认14，0=不自动清理
	RetainCount    int                         `json:"retain_count"` // 最多保留份数，0=不限制
	MonthlyArchive *BackupMonthlyArchiveConfig `json:"monthly_archive,omitempty"`
}

// BackupRecord 备份记录
type BackupRecord struct {
	ID               string                `json:"id"`
	Status           string                `json:"status"`      // pending, running, completed, failed
	BackupType       string                `json:"backup_type"` // postgres
	FileName         string                `json:"file_name"`
	S3Key            string                `json:"s3_key"`
	SizeBytes        int64                 `json:"size_bytes"`
	TriggeredBy      string                `json:"triggered_by"` // manual, scheduled
	ErrorMsg         string                `json:"error_message,omitempty"`
	StartedAt        string                `json:"started_at"`
	FinishedAt       string                `json:"finished_at,omitempty"`
	ExpiresAt        string                `json:"expires_at,omitempty"`     // 过期时间
	Progress         string                `json:"progress,omitempty"`       // "dumping", "uploading", ""
	RestoreStatus    string                `json:"restore_status,omitempty"` // "", "running", "completed", "failed"
	RestoreStartedAt string                `json:"restore_started_at,omitempty"`
	RestoreError     string                `json:"restore_error,omitempty"`
	RestoredAt       string                `json:"restored_at,omitempty"`
	MonthlyArchive   *BackupMonthlyArchive `json:"monthly_archive,omitempty"`
}

// BackupService 数据库备份恢复服务
type BackupService struct {
	settingRepo SettingRepository
	dbCfg       *config.DatabaseConfig
	encryptor   SecretEncryptor
	// encryptionKeyConfigured mirrors cfg.Totp.EncryptionKeyConfigured: false
	// means the secret encryption key was auto-generated and does not survive a
	// restart. Durable-secret writers must refuse to persist new secrets in that
	// mode (#4524).
	encryptionKeyConfigured bool
	storeFactory            BackupObjectStoreFactory
	dumper                  DBDumper
	backupRepo              BackupRepository
	ownerID                 string

	opMu      sync.Mutex // 保护 backingUp/restoring 标志
	backingUp bool
	restoring bool

	storeMu sync.Mutex // 保护 store/s3Cfg 缓存
	store   BackupObjectStore
	s3Cfg   *BackupS3Config

	recordsMu sync.Mutex // 保护 records 的 load/save 操作

	cronMu      sync.Mutex
	cronSched   *cron.Cron
	cronEntryID cron.EntryID

	wg           sync.WaitGroup     // 追踪活跃的备份/恢复 goroutine
	shuttingDown atomic.Bool        // 阻止新备份启动
	bgCtx        context.Context    // 所有后台操作的 parent context
	bgCancel     context.CancelFunc // 取消所有活跃后台操作
}

func NewBackupService(
	settingRepo SettingRepository,
	cfg *config.Config,
	encryptor SecretEncryptor,
	storeFactory BackupObjectStoreFactory,
	dumper DBDumper, repos ...BackupRepository,
) *BackupService {
	bgCtx, bgCancel := context.WithCancel(context.Background())
	var backupRepo BackupRepository
	if len(repos) > 0 {
		backupRepo = repos[0]
	}
	return &BackupService{
		settingRepo:             settingRepo,
		dbCfg:                   &cfg.Database,
		encryptor:               encryptor,
		encryptionKeyConfigured: cfg.Totp.EncryptionKeyConfigured,
		storeFactory:            storeFactory,
		dumper:                  dumper,
		backupRepo:              backupRepo,
		ownerID:                 uuid.NewString(),
		bgCtx:                   bgCtx,
		bgCancel:                bgCancel,
	}
}

// Start 启动定时备份调度器并清理孤立记录
func (s *BackupService) Start() {
	s.cronSched = cron.New()
	s.cronSched.Start()

	// 清理重启后孤立的 running 记录
	s.recoverStaleRecords()

	// 加载已有的定时配置
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	schedule, err := s.GetSchedule(ctx)
	if err != nil {
		logger.LegacyPrintf("service.backup", "[Backup] 加载定时备份配置失败: %v", err)
		return
	}
	if schedule.Enabled && schedule.CronExpr != "" {
		if err := s.applyCronSchedule(schedule); err != nil {
			logger.LegacyPrintf("service.backup", "[Backup] 应用定时备份配置失败: %v", err)
		}
	}
}

// recoverStaleRecords 启动时将孤立的 running 记录标记为 failed
func (s *BackupService) recoverStaleRecords() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	records, err := s.loadRecords(ctx)
	if err != nil {
		return
	}
	for i := range records {
		if records[i].Status == "running" {
			records[i].Status = "failed"
			records[i].ErrorMsg = "interrupted by server restart"
			records[i].Progress = ""
			records[i].FinishedAt = time.Now().Format(time.RFC3339)
			_ = s.saveRecord(ctx, &records[i])
			logger.LegacyPrintf("service.backup", "[Backup] recovered stale running record: %s", records[i].ID)
		}
		if records[i].RestoreStatus == "running" {
			records[i].RestoreStatus = "failed"
			records[i].RestoreError = "interrupted by server restart"
			_ = s.saveRecord(ctx, &records[i])
			logger.LegacyPrintf("service.backup", "[Backup] recovered stale restoring record: %s", records[i].ID)
		}
	}
}

// Stop 停止定时备份并等待活跃操作完成
func (s *BackupService) Stop() {
	s.shuttingDown.Store(true)

	s.cronMu.Lock()
	if s.cronSched != nil {
		s.cronSched.Stop()
	}
	s.cronMu.Unlock()

	// 等待活跃备份/恢复完成（最多 5 分钟）
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		logger.LegacyPrintf("service.backup", "[Backup] all active operations finished")
	case <-time.After(5 * time.Minute):
		logger.LegacyPrintf("service.backup", "[Backup] shutdown timeout after 5min, cancelling active operations")
		if s.bgCancel != nil {
			s.bgCancel() // 取消所有后台操作
		}
		// 给 goroutine 时间响应取消并完成清理
		select {
		case <-done:
			logger.LegacyPrintf("service.backup", "[Backup] active operations cancelled and cleaned up")
		case <-time.After(10 * time.Second):
			logger.LegacyPrintf("service.backup", "[Backup] goroutine cleanup timed out")
		}
	}
}

// ─── S3 配置管理 ───

// EncryptionKeyConfigured reports whether a fixed (explicitly configured) secret
// encryption key is in use. When false the key is auto-generated on every start
// and secrets encrypted with it cannot be recovered after a restart, so callers
// that persist durable secrets must refuse to do so (#4524).
func (s *BackupService) EncryptionKeyConfigured() bool {
	return s != nil && s.encryptionKeyConfigured
}

func (s *BackupService) GetS3Config(ctx context.Context) (*BackupS3Config, error) {
	cfg, err := s.loadS3Config(ctx)
	if err != nil {
		return nil, err
	}
	if cfg == nil {
		return &BackupS3Config{}, nil
	}
	// 脱敏返回
	cfg.SecretAccessKey = ""
	return cfg, nil
}

func (s *BackupService) UpdateS3Config(ctx context.Context, cfg BackupS3Config) (*BackupS3Config, error) {
	// 如果没提供 secret，保留原有值。loadS3Config 会解密，所以这里拿到的是明文，
	// 和调用方新填的 secret 一样，都必须走下面的加密再落库。
	if cfg.SecretAccessKey == "" {
		old, _ := s.loadS3Config(ctx)
		if old != nil {
			cfg.SecretAccessKey = old.SecretAccessKey
		}
	}

	// 加密 SecretAccessKey。这一步不能只在“调用方填了新 secret”时做：表单保存成功
	// 后本函数会清空返回值里的 secret，所以第二次保存（改端点、存定时配置）送上来的
	// secret 是空的，会走上面的分支继承旧值。若那条路径跳过加密，明文就会覆盖掉库里
	// 的密文，而读取侧“兼容未加密旧数据”的回退会把这件事永久掩盖成一条日志。
	if cfg.SecretAccessKey != "" {
		// 拒绝用自动生成的临时密钥加密：该密钥每次重启都会变化，落库的密文在
		// 重启/升级后无法解密（#4524）。与支付、TOTP 的处理保持一致。
		if !s.encryptionKeyConfigured {
			return nil, ErrSecretEncryptionKeyNotConfigured
		}
		encrypted, err := s.encryptor.Encrypt(cfg.SecretAccessKey)
		if err != nil {
			return nil, fmt.Errorf("encrypt secret: %w", err)
		}
		cfg.SecretAccessKey = encrypted
	}

	data, err := json.Marshal(cfg)
	if err != nil {
		return nil, fmt.Errorf("marshal s3 config: %w", err)
	}
	if err := s.settingRepo.Set(ctx, settingKeyBackupS3Config, string(data)); err != nil {
		return nil, fmt.Errorf("save s3 config: %w", err)
	}

	// 清除缓存的 S3 客户端
	s.storeMu.Lock()
	s.store = nil
	s.s3Cfg = nil
	s.storeMu.Unlock()

	cfg.SecretAccessKey = ""
	return &cfg, nil
}

func (s *BackupService) TestS3Connection(ctx context.Context, cfg BackupS3Config) error {
	// 如果没提供 secret，用已保存的
	if cfg.SecretAccessKey == "" {
		old, _ := s.loadS3Config(ctx)
		if old != nil {
			cfg.SecretAccessKey = old.SecretAccessKey
		}
	}

	if cfg.Bucket == "" || cfg.AccessKeyID == "" || cfg.SecretAccessKey == "" {
		return fmt.Errorf("incomplete S3 config: bucket, access_key_id, secret_access_key are required")
	}

	store, err := s.storeFactory(ctx, &cfg)
	if err != nil {
		return err
	}
	return store.HeadBucket(ctx)
}

// ─── 定时备份管理 ───

func (s *BackupService) GetSchedule(ctx context.Context) (*BackupScheduleConfig, error) {
	raw, err := s.settingRepo.GetValue(ctx, settingKeyBackupSchedule)
	if err != nil && !errors.Is(err, ErrSettingNotFound) {
		return nil, fmt.Errorf("load backup schedule: %w", err)
	}
	if raw == "" {
		return &BackupScheduleConfig{
			RetainDays:  14,
			RetainCount: 10,
			MonthlyArchive: &BackupMonthlyArchiveConfig{
				Enabled:     false,
				Days:        []int{1},
				RetainCount: defaultBackupMonthlyArchiveRetainCount,
			},
		}, nil
	}
	var cfg BackupScheduleConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return nil, infraerrors.InternalServer("BACKUP_SCHEDULE_CORRUPT", "backup schedule data is corrupted")
	}
	return &cfg, nil
}

func (s *BackupService) UpdateSchedule(ctx context.Context, cfg BackupScheduleConfig) (*BackupScheduleConfig, error) {
	if err := validateBackupRetention(&cfg); err != nil {
		return nil, err
	}
	if cfg.Enabled && cfg.CronExpr == "" {
		return nil, infraerrors.BadRequest("INVALID_CRON", "cron expression is required when schedule is enabled")
	}
	// 验证 cron 表达式
	if cfg.CronExpr != "" {
		parser := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)
		if _, err := parser.Parse(cfg.CronExpr); err != nil {
			return nil, infraerrors.BadRequest("INVALID_CRON", fmt.Sprintf("invalid cron expression: %v", err))
		}
	}

	data, err := json.Marshal(cfg)
	if err != nil {
		return nil, fmt.Errorf("marshal schedule config: %w", err)
	}
	if err := s.settingRepo.Set(ctx, settingKeyBackupSchedule, string(data)); err != nil {
		return nil, fmt.Errorf("save schedule config: %w", err)
	}

	// 应用或停止定时任务
	if cfg.Enabled {
		if err := s.applyCronSchedule(&cfg); err != nil {
			return nil, err
		}
	} else {
		s.removeCronSchedule()
	}

	return &cfg, nil
}

func (s *BackupService) applyCronSchedule(cfg *BackupScheduleConfig) error {
	s.cronMu.Lock()
	defer s.cronMu.Unlock()

	if s.cronSched == nil {
		return fmt.Errorf("cron scheduler not initialized")
	}

	// 移除旧任务
	if s.cronEntryID != 0 {
		s.cronSched.Remove(s.cronEntryID)
		s.cronEntryID = 0
	}

	entryID, err := s.cronSched.AddFunc(cfg.CronExpr, func() {
		s.runScheduledBackup()
	})
	if err != nil {
		return infraerrors.BadRequest("INVALID_CRON", fmt.Sprintf("failed to schedule: %v", err))
	}
	s.cronEntryID = entryID
	logger.LegacyPrintf("service.backup", "[Backup] 定时备份已启用: %s", cfg.CronExpr)
	return nil
}

func (s *BackupService) removeCronSchedule() {
	s.cronMu.Lock()
	defer s.cronMu.Unlock()
	if s.cronSched != nil && s.cronEntryID != 0 {
		s.cronSched.Remove(s.cronEntryID)
		s.cronEntryID = 0
		logger.LegacyPrintf("service.backup", "[Backup] 定时备份已停用")
	}
}

func (s *BackupService) runScheduledBackup() {
	s.wg.Add(1)
	defer s.wg.Done()

	ctx, cancel := context.WithTimeout(s.bgCtx, 30*time.Minute)
	defer cancel()
	if s.backupRepo != nil {
		ok, err := s.backupRepo.AcquireBackupLease(ctx, "scheduled-backup", s.ownerID, time.Now().Add(35*time.Minute))
		if err != nil || !ok {
			if err != nil {
				logger.LegacyPrintf("service.backup", "[Backup] lease acquire failed: %v", err)
			}
			return
		}
		defer func() { _ = s.backupRepo.ReleaseBackupLease(context.Background(), "scheduled-backup", s.ownerID) }()
	}

	// 读取定时备份配置中的过期天数
	schedule, err := s.GetSchedule(ctx)
	if err != nil {
		logger.LegacyPrintf("service.backup", "[Backup] 加载备份配置失败: %v", err)
		return
	}
	expireDays := 14 // 默认14天过期
	if schedule != nil {
		expireDays = schedule.RetainDays
	}

	logger.LegacyPrintf("service.backup", "[Backup] 开始执行定时备份, 过期天数: %d", expireDays)
	record, err := s.createBackup(ctx, "scheduled", expireDays, schedule)
	if err != nil {
		if errors.Is(err, ErrBackupInProgress) {
			logger.LegacyPrintf("service.backup", "[Backup] 定时备份跳过: 已有备份正在进行中")
		} else {
			logger.LegacyPrintf("service.backup", "[Backup] 定时备份失败: %v", err)
		}
		return
	}
	logger.LegacyPrintf("service.backup", "[Backup] 定时备份完成: id=%s size=%d", record.ID, record.SizeBytes)

	// 清理过期备份（复用已加载的 schedule）
	if schedule == nil {
		return
	}
	if err := s.cleanupOldBackups(ctx, schedule); err != nil {
		logger.LegacyPrintf("service.backup", "[Backup] 清理过期备份失败: %v", err)
	}
}

// BackupPartObjectKey returns the deterministic object-store key for a backup part.
// Both S3 upload/download and manifest persistence/cleanup share this exact format.
func BackupPartObjectKey(baseKey string, partNo int) string {
	return fmt.Sprintf("%s.part-%05d", baseKey, partNo)
}

// resolveBackupPartObjectKey resolves the actual S3 object key for a manifest part.
// Handles both new manifests (which store "<baseKey>.part-00001") and legacy manifests
// (where ObjectKey was stored empty or equal to the base aggregate key).
func resolveBackupPartObjectKey(baseKey string, part BackupManifestPart) string {
	objKey := strings.TrimSpace(part.ObjectKey)
	if objKey == "" || objKey == baseKey {
		return BackupPartObjectKey(baseKey, part.PartNo)
	}
	return objKey
}

// uploadManifested streams a gzip stream into independently persisted parts.
// Existing single-object uploads remain readable through Download fallback.
func (s *BackupService) uploadManifested(ctx context.Context, store BackupObjectStore, backupID, key string, body io.Reader) (int64, string, error) {
	if s.backupRepo == nil {
		sz, err := store.Upload(ctx, key, body, "application/gzip")
		return sz, "", err
	}
	if err := s.backupRepo.CreateBackupManifest(ctx, BackupManifest{BackupID: backupID, Status: "uploading", ObjectKey: key, CreatedAt: time.Now(), UpdatedAt: time.Now()}); err != nil {
		manifest, getErr := s.backupRepo.GetBackupManifest(ctx, backupID)
		if getErr != nil || manifest == nil || manifest.ObjectKey != key || manifest.Status == "complete" {
			return 0, "", err
		}
	}
	existing, err := s.backupRepo.ListBackupManifestParts(ctx, backupID)
	if err != nil {
		return 0, "", err
	}
	completed := make(map[int]BackupManifestPart, len(existing))
	for _, p := range existing {
		if p.Status == "complete" {
			completed[p.PartNo] = p
		}
	}
	buf := make([]byte, BackupPartSizeBytes)
	partNo := 1
	var total int64
	hash := sha256.New()
	for {
		n, readErr := io.ReadFull(body, buf)
		if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
			return total, "", readErr
		}
		if n > 0 {
			part := buf[:n]
			if previous, ok := completed[partNo]; ok {
				sum := sha256.Sum256(part)
				if previous.SizeBytes == int64(n) && (previous.SHA256 == "" || previous.SHA256 == hex.EncodeToString(sum[:])) {
					_, _ = hash.Write(part)
					total += int64(n)
					partNo++
					if readErr == io.EOF || readErr == io.ErrUnexpectedEOF {
						break
					}
					continue
				}
			}
			partKey := BackupPartObjectKey(key, partNo)
			sz, digest, err := store.UploadPart(ctx, key, partNo, bytes.NewReader(part), "application/gzip")
			if err != nil {
				msg := err.Error()
				partErr := s.backupRepo.UpsertBackupManifestPart(ctx, BackupManifestPart{BackupID: backupID, PartNo: partNo, ObjectKey: partKey, Status: "failed", ErrorMessage: &msg})
				manifestErr := s.backupRepo.UpdateBackupManifest(ctx, backupID, "failed", total, "", &msg, nil)
				if partErr != nil {
					return total, "", fmt.Errorf("upload part: %w; persist failed part: %v", err, partErr)
				}
				if manifestErr != nil {
					return total, "", fmt.Errorf("upload part: %w; persist failed manifest: %v", err, manifestErr)
				}
				return total, "", err
			}
			_, _ = hash.Write(part)
			total += sz
			if err := s.backupRepo.UpsertBackupManifestPart(ctx, BackupManifestPart{BackupID: backupID, PartNo: partNo, ObjectKey: partKey, SizeBytes: sz, SHA256: digest, Status: "complete"}); err != nil {
				return total, digest, err
			}
			partNo++
		}
		if readErr == io.EOF || readErr == io.ErrUnexpectedEOF {
			break
		}
	}
	digest := hex.EncodeToString(hash.Sum(nil))
	// Materialize a compatible aggregate object for existing presigned-download
	// clients. Restore still uses the manifest parts and verifies every digest.
	parts, err := s.backupRepo.ListBackupManifestParts(ctx, backupID)
	if err != nil {
		return total, digest, err
	}
	uploadErr := func() error {
		file, err := materializeBackupAggregate(ctx, store, key, parts, partNo-1, total, digest, newBackupAggregateFile)
		if err != nil {
			return err
		}
		defer removeBackupAggregateFile(file)
		var uploaded int64
		if sized, ok := store.(sizedBackupObjectStore); ok {
			// Preserve *os.File's Seek method: the SDK needs it to rewind
			// after a retryable transport or object-storage error.
			uploaded, err = sized.UploadWithLength(ctx, key, file, "application/gzip", total)
		} else {
			uploaded, err = store.Upload(ctx, key, file, "application/gzip")
		}
		if err == nil && uploaded != total {
			err = fmt.Errorf("aggregate upload size mismatch: got %d, want %d", uploaded, total)
		}
		return err
	}()
	if uploadErr != nil {
		msg := uploadErr.Error()
		// Persist failure even if cancellation ended the upload context.
		failureCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := s.backupRepo.UpdateBackupManifest(failureCtx, backupID, "failed", total, digest, &msg, nil); err != nil {
			return total, digest, fmt.Errorf("aggregate upload: %w; persist failed manifest: %v", uploadErr, err)
		}
		return total, digest, uploadErr
	}
	now := time.Now()
	if err := s.backupRepo.UpdateBackupManifest(ctx, backupID, "complete", total, digest, nil, &now); err != nil {
		return total, digest, err
	}
	return total, digest, nil
}

func (s *BackupService) acquireBackupExecutionLease(ctx context.Context) (func(), error) {
	if s.backupRepo == nil {
		return func() {}, nil
	}
	ok, err := s.backupRepo.AcquireBackupLease(ctx, "backup-execution", s.ownerID, time.Now().Add(35*time.Minute))
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrBackupInProgress
	}
	return func() { _ = s.backupRepo.ReleaseBackupLease(context.Background(), "backup-execution", s.ownerID) }, nil
}

// ─── 备份/恢复核心 ───

// CreateBackup 创建全量数据库备份并上传到 S3（流式处理）
// expireDays: 备份过期天数，0=永不过期，默认14天
func (s *BackupService) CreateBackup(ctx context.Context, triggeredBy string, expireDays int) (*BackupRecord, error) {
	return s.createBackup(ctx, triggeredBy, expireDays, nil)
}

func (s *BackupService) createBackup(ctx context.Context, triggeredBy string, expireDays int, schedule *BackupScheduleConfig) (*BackupRecord, error) {
	if s.shuttingDown.Load() {
		return nil, infraerrors.ServiceUnavailable("SERVER_SHUTTING_DOWN", "server is shutting down")
	}

	s.opMu.Lock()
	if s.backingUp {
		s.opMu.Unlock()
		return nil, ErrBackupInProgress
	}
	s.backingUp = true
	s.opMu.Unlock()
	releaseLease, err := s.acquireBackupExecutionLease(ctx)
	if err != nil {
		s.opMu.Lock()
		s.backingUp = false
		s.opMu.Unlock()
		return nil, err
	}
	defer releaseLease()
	defer func() {
		s.opMu.Lock()
		s.backingUp = false
		s.opMu.Unlock()
	}()

	s3Cfg, err := s.loadS3Config(ctx)
	if err != nil {
		return nil, err
	}
	if s3Cfg == nil || !s3Cfg.IsConfigured() {
		return nil, ErrBackupS3NotConfigured
	}

	objectStore, err := s.getOrCreateStore(ctx, s3Cfg)
	if err != nil {
		return nil, fmt.Errorf("init object store: %w", err)
	}

	now := time.Now()
	backupID := uuid.New().String()[:8]
	fileName := fmt.Sprintf("%s_%s_%s.sql.gz", s.dbCfg.DBName, now.Format("20060102_150405"), backupID)
	s3Key := s.buildS3Key(s3Cfg, fileName)

	var expiresAt string
	if expireDays > 0 {
		expiresAt = now.AddDate(0, 0, expireDays).Format(time.RFC3339)
	}

	record := &BackupRecord{
		ID:          backupID,
		Status:      "running",
		BackupType:  "postgres",
		FileName:    fileName,
		S3Key:       s3Key,
		TriggeredBy: triggeredBy,
		StartedAt:   now.Format(time.RFC3339),
		ExpiresAt:   expiresAt,
	}

	// 流式执行: pg_dump -> gzip -> S3 upload
	dumpReader, err := s.dumper.Dump(ctx)
	if err != nil {
		record.Status = "failed"
		record.ErrorMsg = fmt.Sprintf("pg_dump failed: %v", err)
		record.FinishedAt = time.Now().Format(time.RFC3339)
		_ = s.saveRecord(ctx, record)
		return record, fmt.Errorf("pg_dump: %w", err)
	}

	// 使用 io.Pipe 将 gzip 压缩数据流式传递给 S3 上传
	pr, pw := io.Pipe()
	gzipDone := make(chan error, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				pw.CloseWithError(fmt.Errorf("gzip goroutine panic: %v", r)) //nolint:errcheck
				gzipDone <- fmt.Errorf("gzip goroutine panic: %v", r)
			}
		}()
		gzWriter := gzip.NewWriter(pw)
		var gzErr error
		_, gzErr = io.Copy(gzWriter, dumpReader)
		if closeErr := gzWriter.Close(); closeErr != nil && gzErr == nil {
			gzErr = closeErr
		}
		if closeErr := dumpReader.Close(); closeErr != nil && gzErr == nil {
			gzErr = closeErr
		}
		if gzErr != nil {
			_ = pw.CloseWithError(gzErr)
		} else {
			_ = pw.Close()
		}
		gzipDone <- gzErr
	}()

	sizeBytes, _, err := s.uploadManifested(ctx, objectStore, backupID, s3Key, pr)
	if err != nil {
		_ = pr.CloseWithError(err) // 确保 gzip goroutine 不会悬挂
		gzErr := <-gzipDone        // 安全等待 gzip goroutine 完成
		record.Status = "failed"
		errMsg := fmt.Sprintf("S3 upload failed: %v", err)
		if gzErr != nil {
			errMsg = fmt.Sprintf("gzip/dump failed: %v", gzErr)
		}
		record.ErrorMsg = errMsg
		record.FinishedAt = time.Now().Format(time.RFC3339)
		_ = s.saveRecord(ctx, record)
		return record, fmt.Errorf("backup upload: %w", err)
	}
	if gzExitErr := <-gzipDone; gzExitErr != nil { // 确保 gzip goroutine 已退出
		logger.LegacyPrintf("service.backup", "[Backup] gzip goroutine exit error after upload: %v", gzExitErr)
	}

	record.SizeBytes = sizeBytes
	record.Status = "completed"
	record.FinishedAt = time.Now().Format(time.RFC3339)
	if err := s.saveRecordWithArchive(ctx, record, schedule); err != nil {
		return record, fmt.Errorf("save completed backup: %w", err)
	}

	return record, nil
}

// StartBackup 异步创建备份，立即返回 running 状态的记录
func (s *BackupService) StartBackup(ctx context.Context, triggeredBy string, expireDays int) (*BackupRecord, error) {
	if s.shuttingDown.Load() {
		return nil, infraerrors.ServiceUnavailable("SERVER_SHUTTING_DOWN", "server is shutting down")
	}

	s.opMu.Lock()
	if s.backingUp {
		s.opMu.Unlock()
		return nil, ErrBackupInProgress
	}
	s.backingUp = true
	s.opMu.Unlock()
	releaseLease, err := s.acquireBackupExecutionLease(ctx)
	if err != nil {
		s.opMu.Lock()
		s.backingUp = false
		s.opMu.Unlock()
		return nil, err
	}

	// 初始化阶段出错时自动重置标志
	launched := false
	defer func() {
		if !launched {
			releaseLease()
			s.opMu.Lock()
			s.backingUp = false
			s.opMu.Unlock()
		}
	}()

	// 在返回前加载 S3 配置和创建 store，避免 goroutine 中配置被修改
	s3Cfg, err := s.loadS3Config(ctx)
	if err != nil {
		return nil, err
	}
	if s3Cfg == nil || !s3Cfg.IsConfigured() {
		return nil, ErrBackupS3NotConfigured
	}

	objectStore, err := s.getOrCreateStore(ctx, s3Cfg)
	if err != nil {
		return nil, fmt.Errorf("init object store: %w", err)
	}

	now := time.Now()
	backupID := uuid.New().String()[:8]
	fileName := fmt.Sprintf("%s_%s_%s.sql.gz", s.dbCfg.DBName, now.Format("20060102_150405"), backupID)
	s3Key := s.buildS3Key(s3Cfg, fileName)

	var expiresAt string
	if expireDays > 0 {
		expiresAt = now.AddDate(0, 0, expireDays).Format(time.RFC3339)
	}

	record := &BackupRecord{
		ID:          backupID,
		Status:      "running",
		BackupType:  "postgres",
		FileName:    fileName,
		S3Key:       s3Key,
		TriggeredBy: triggeredBy,
		StartedAt:   now.Format(time.RFC3339),
		ExpiresAt:   expiresAt,
		Progress:    "pending",
	}

	if err := s.saveRecord(ctx, record); err != nil {
		return nil, fmt.Errorf("save initial record: %w", err)
	}

	launched = true
	// 在启动 goroutine 前完成拷贝，避免数据竞争
	result := *record

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer releaseLease()
		defer func() {
			s.opMu.Lock()
			s.backingUp = false
			s.opMu.Unlock()
		}()
		defer func() {
			if r := recover(); r != nil {
				logger.LegacyPrintf("service.backup", "[Backup] panic recovered: %v", r)
				record.Status = "failed"
				record.ErrorMsg = fmt.Sprintf("internal panic: %v", r)
				record.Progress = ""
				record.FinishedAt = time.Now().Format(time.RFC3339)
				_ = s.saveRecord(context.Background(), record)
			}
		}()
		s.executeBackup(record, objectStore)
	}()

	return &result, nil
}

// executeBackup 后台执行备份（独立于 HTTP context）
func (s *BackupService) executeBackup(record *BackupRecord, objectStore BackupObjectStore) {
	ctx, cancel := context.WithTimeout(s.bgCtx, 30*time.Minute)
	defer cancel()

	// 阶段1: pg_dump
	record.Progress = "dumping"
	_ = s.saveRecord(ctx, record)

	dumpReader, err := s.dumper.Dump(ctx)
	if err != nil {
		record.Status = "failed"
		record.ErrorMsg = fmt.Sprintf("pg_dump failed: %v", err)
		record.Progress = ""
		record.FinishedAt = time.Now().Format(time.RFC3339)
		_ = s.saveRecord(context.Background(), record)
		return
	}

	// 阶段2: gzip + upload
	record.Progress = "uploading"
	_ = s.saveRecord(ctx, record)

	pr, pw := io.Pipe()
	gzipDone := make(chan error, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				pw.CloseWithError(fmt.Errorf("gzip goroutine panic: %v", r)) //nolint:errcheck
				gzipDone <- fmt.Errorf("gzip goroutine panic: %v", r)
			}
		}()
		gzWriter := gzip.NewWriter(pw)
		var gzErr error
		_, gzErr = io.Copy(gzWriter, dumpReader)
		if closeErr := gzWriter.Close(); closeErr != nil && gzErr == nil {
			gzErr = closeErr
		}
		if closeErr := dumpReader.Close(); closeErr != nil && gzErr == nil {
			gzErr = closeErr
		}
		if gzErr != nil {
			_ = pw.CloseWithError(gzErr)
		} else {
			_ = pw.Close()
		}
		gzipDone <- gzErr
	}()

	sizeBytes, _, err := s.uploadManifested(ctx, objectStore, record.ID, record.S3Key, pr)
	if err != nil {
		_ = pr.CloseWithError(err) // 确保 gzip goroutine 不会悬挂
		gzErr := <-gzipDone        // 安全等待 gzip goroutine 完成
		record.Status = "failed"
		errMsg := fmt.Sprintf("S3 upload failed: %v", err)
		if gzErr != nil {
			errMsg = fmt.Sprintf("gzip/dump failed: %v", gzErr)
		}
		record.ErrorMsg = errMsg
		record.Progress = ""
		record.FinishedAt = time.Now().Format(time.RFC3339)
		_ = s.saveRecord(context.Background(), record)
		return
	}
	if gzExitErr := <-gzipDone; gzExitErr != nil { // 确保 gzip goroutine 已退出
		logger.LegacyPrintf("service.backup", "[Backup] gzip goroutine exit error after upload: %v", gzExitErr)
	}

	record.SizeBytes = sizeBytes
	record.Status = "completed"
	record.Progress = ""
	record.FinishedAt = time.Now().Format(time.RFC3339)
	if err := s.saveRecord(context.Background(), record); err != nil {
		logger.LegacyPrintf("service.backup", "[Backup] 保存备份记录失败: %v", err)
	}
}

// RestoreBackup 从 S3 下载备份并流式恢复到数据库
func (s *BackupService) RestoreBackup(ctx context.Context, backupID string) error {
	s.opMu.Lock()
	if s.restoring {
		s.opMu.Unlock()
		return ErrRestoreInProgress
	}
	s.restoring = true
	s.opMu.Unlock()
	defer func() {
		s.opMu.Lock()
		s.restoring = false
		s.opMu.Unlock()
	}()

	record, err := s.GetBackupRecord(ctx, backupID)
	if err != nil {
		return err
	}
	if record.Status != "completed" {
		return infraerrors.BadRequest("BACKUP_NOT_COMPLETED", "can only restore from a completed backup")
	}

	s3Cfg, err := s.loadS3Config(ctx)
	if err != nil {
		return err
	}
	objectStore, err := s.getOrCreateStore(ctx, s3Cfg)
	if err != nil {
		return fmt.Errorf("init object store: %w", err)
	}

	body, err := s.openBackupBody(ctx, objectStore, backupID, record.S3Key)
	if err != nil {
		return fmt.Errorf("S3 download failed: %w", err)
	}
	defer func() { _ = body.Close() }()

	// 流式解压 gzip -> psql（不将全部数据加载到内存）
	gzReader, err := gzip.NewReader(body)
	if err != nil {
		return fmt.Errorf("gzip reader: %w", err)
	}
	defer func() { _ = gzReader.Close() }()

	// 流式恢复
	if err := s.dumper.Restore(ctx, gzReader); err != nil {
		return fmt.Errorf("pg restore: %w", err)
	}

	return nil
}

type backupPartReadCloser struct {
	*io.PipeReader
	cancel context.CancelFunc
}

func (r *backupPartReadCloser) Close() error {
	r.cancel()
	return r.PipeReader.Close()
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (w *countingWriter) Write(p []byte) (int, error) {
	n, err := w.w.Write(p)
	w.n += int64(n)
	return n, err
}

func (s *BackupService) openBackupBody(ctx context.Context, store BackupObjectStore, backupID, key string) (io.ReadCloser, error) {
	if s.backupRepo == nil {
		return store.Download(ctx, key)
	}
	m, err := s.backupRepo.GetBackupManifest(ctx, backupID)
	if err != nil {
		return nil, fmt.Errorf("load backup manifest: %w", err)
	}
	if m == nil {
		return store.Download(ctx, key)
	}
	if m.Status != "complete" {
		return nil, fmt.Errorf("backup manifest is %s", m.Status)
	}
	parts, err := s.backupRepo.ListBackupManifestParts(ctx, backupID)
	if err != nil {
		return nil, fmt.Errorf("load backup manifest parts: %w", err)
	}
	if len(parts) == 0 {
		return nil, fmt.Errorf("backup manifest has no parts")
	}
	streamCtx, cancel := context.WithCancel(ctx)
	pr, pw := io.Pipe()
	go func() {
		defer cancel()
		wholeHash := sha256.New()
		var total int64
		for _, p := range parts {
			if p.Status != "complete" {
				_ = pw.CloseWithError(fmt.Errorf("backup part %d is not complete", p.PartNo))
				return
			}
			body, downloadErr := store.DownloadPart(streamCtx, key, p.PartNo)
			if downloadErr != nil {
				_ = pw.CloseWithError(downloadErr)
				return
			}
			partHash := sha256.New()
			partWriter := &countingWriter{w: io.MultiWriter(pw, partHash, wholeHash)}
			_, copyErr := io.Copy(partWriter, body)
			closeErr := body.Close()
			if copyErr != nil {
				_ = pw.CloseWithError(copyErr)
				return
			}
			if closeErr != nil {
				_ = pw.CloseWithError(closeErr)
				return
			}
			partDigest := hex.EncodeToString(partHash.Sum(nil))
			if partWriter.n != p.SizeBytes || (p.SHA256 != "" && partDigest != p.SHA256) {
				_ = pw.CloseWithError(fmt.Errorf("backup part %d checksum or size mismatch", p.PartNo))
				return
			}
			total += partWriter.n
		}
		wholeDigest := hex.EncodeToString(wholeHash.Sum(nil))
		if total != m.TotalSizeBytes || (m.SHA256 != "" && wholeDigest != m.SHA256) {
			_ = pw.CloseWithError(fmt.Errorf("backup manifest checksum or size mismatch"))
			return
		}
		_ = pw.Close()
	}()
	_ = streamCtx
	return &backupPartReadCloser{PipeReader: pr, cancel: cancel}, nil
}

// StartRestore 异步恢复备份，立即返回
func (s *BackupService) StartRestore(ctx context.Context, backupID string) (*BackupRecord, error) {
	if s.shuttingDown.Load() {
		return nil, infraerrors.ServiceUnavailable("SERVER_SHUTTING_DOWN", "server is shutting down")
	}

	s.opMu.Lock()
	if s.restoring {
		s.opMu.Unlock()
		return nil, ErrRestoreInProgress
	}
	s.restoring = true
	s.opMu.Unlock()

	// 初始化阶段出错时自动重置标志
	launched := false
	defer func() {
		if !launched {
			s.opMu.Lock()
			s.restoring = false
			s.opMu.Unlock()
		}
	}()

	record, err := s.GetBackupRecord(ctx, backupID)
	if err != nil {
		return nil, err
	}
	if record.Status != "completed" {
		return nil, infraerrors.BadRequest("BACKUP_NOT_COMPLETED", "can only restore from a completed backup")
	}

	s3Cfg, err := s.loadS3Config(ctx)
	if err != nil {
		return nil, err
	}
	objectStore, err := s.getOrCreateStore(ctx, s3Cfg)
	if err != nil {
		return nil, fmt.Errorf("init object store: %w", err)
	}

	record.RestoreStatus = "running"
	record.RestoreStartedAt = time.Now().Format(time.RFC3339)
	record.RestoreError = ""
	if err := s.saveRecord(ctx, record); err != nil {
		return nil, err
	}

	launched = true
	result := *record

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer func() {
			s.opMu.Lock()
			s.restoring = false
			s.opMu.Unlock()
		}()
		defer func() {
			if r := recover(); r != nil {
				logger.LegacyPrintf("service.backup", "[Backup] restore panic recovered: %v", r)
				record.RestoreStatus = "failed"
				record.RestoreError = fmt.Sprintf("internal panic: %v", r)
				_ = s.saveRecord(context.Background(), record)
			}
		}()
		s.executeRestore(record, objectStore)
	}()

	return &result, nil
}

// executeRestore 后台执行恢复
func (s *BackupService) executeRestore(record *BackupRecord, objectStore BackupObjectStore) {
	ctx, cancel := context.WithTimeout(s.bgCtx, 30*time.Minute)
	defer cancel()

	body, err := s.openBackupBody(ctx, objectStore, record.ID, record.S3Key)
	if err != nil {
		record.RestoreStatus = "failed"
		record.RestoreError = fmt.Sprintf("S3 download failed: %v", err)
		_ = s.saveRecord(context.Background(), record)
		return
	}
	defer func() { _ = body.Close() }()

	gzReader, err := gzip.NewReader(body)
	if err != nil {
		record.RestoreStatus = "failed"
		record.RestoreError = fmt.Sprintf("gzip reader: %v", err)
		_ = s.saveRecord(context.Background(), record)
		return
	}
	defer func() { _ = gzReader.Close() }()

	if err := s.dumper.Restore(ctx, gzReader); err != nil {
		record.RestoreStatus = "failed"
		record.RestoreError = fmt.Sprintf("pg restore: %v", err)
		_ = s.saveRecord(context.Background(), record)
		return
	}

	record.RestoreStatus = "completed"
	record.RestoredAt = time.Now().Format(time.RFC3339)
	if err := s.saveRecord(context.Background(), record); err != nil {
		logger.LegacyPrintf("service.backup", "[Backup] 保存恢复记录失败: %v", err)
	}
}

// ─── 备份记录管理 ───

func (s *BackupService) ListBackups(ctx context.Context) ([]BackupRecord, error) {
	records, err := s.loadRecords(ctx)
	if err != nil {
		return nil, err
	}
	// 倒序返回（最新在前）
	sort.Slice(records, func(i, j int) bool {
		return backupStartedAfter(records[i], records[j])
	})
	return records, nil
}

func (s *BackupService) GetBackupRecord(ctx context.Context, backupID string) (*BackupRecord, error) {
	records, err := s.loadRecords(ctx)
	if err != nil {
		return nil, err
	}
	for i := range records {
		if records[i].ID == backupID {
			return &records[i], nil
		}
	}
	return nil, ErrBackupNotFound
}

func (s *BackupService) DeleteBackup(ctx context.Context, backupID string) error {
	return s.deleteBackup(ctx, backupID, false)
}

// DeleteArchivedBackup requires explicit caller confirmation to delete an archived backup.
func (s *BackupService) DeleteArchivedBackup(ctx context.Context, backupID string) error {
	return s.deleteBackup(ctx, backupID, true)
}

func (s *BackupService) deleteBackup(ctx context.Context, backupID string, deleteArchived bool) error {
	s.recordsMu.Lock()
	defer s.recordsMu.Unlock()

	records, err := s.loadRecordsLocked(ctx)
	if err != nil {
		return err
	}

	var found *BackupRecord
	var remaining []BackupRecord
	for i := range records {
		if records[i].ID == backupID {
			found = &records[i]
		} else {
			remaining = append(remaining, records[i])
		}
	}
	if found == nil {
		return ErrBackupNotFound
	}
	if found.Status == "running" {
		return ErrBackupInProgress
	}
	if found.MonthlyArchive != nil && !deleteArchived {
		return ErrBackupArchiveProtected
	}
	if found.RestoreStatus == "running" {
		return ErrRestoreInProgress
	}

	// 从 S3 删除（包含 manifest 分卷与聚合对象）
	if found.S3Key != "" && found.Status == "completed" {
		if err := s.deleteS3Object(ctx, found.ID, found.S3Key); err != nil {
			return fmt.Errorf("delete backup objects: %w", err)
		}
	}

	return s.saveRecordsLocked(ctx, remaining)
}

// GetBackupDownloadURL 获取备份文件预签名下载 URL
func (s *BackupService) GetBackupDownloadURL(ctx context.Context, backupID string) (string, error) {
	record, err := s.GetBackupRecord(ctx, backupID)
	if err != nil {
		return "", err
	}
	if record.Status != "completed" {
		return "", infraerrors.BadRequest("BACKUP_NOT_COMPLETED", "backup is not completed")
	}

	s3Cfg, err := s.loadS3Config(ctx)
	if err != nil {
		return "", err
	}
	objectStore, err := s.getOrCreateStore(ctx, s3Cfg)
	if err != nil {
		return "", err
	}

	url, err := objectStore.PresignURL(ctx, record.S3Key, 1*time.Hour)
	if err != nil {
		return "", fmt.Errorf("presign url: %w", err)
	}
	return url, nil
}

// ─── 内部方法 ───

func (s *BackupService) loadS3Config(ctx context.Context) (*BackupS3Config, error) {
	raw, err := s.settingRepo.GetValue(ctx, settingKeyBackupS3Config)
	if err != nil || raw == "" {
		return nil, nil //nolint:nilnil // no config is a valid state
	}
	var cfg BackupS3Config
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return nil, ErrBackupS3ConfigCorrupt
	}
	// 解密 SecretAccessKey
	if cfg.SecretAccessKey != "" {
		decrypted, err := s.encryptor.Decrypt(cfg.SecretAccessKey)
		if err != nil {
			// 兼容未加密的旧数据：如果解密失败，保持原值
			logger.LegacyPrintf("service.backup", "[Backup] S3 SecretAccessKey 解密失败（可能是旧的未加密数据）: %v", err)
		} else {
			cfg.SecretAccessKey = decrypted
		}
	}
	return &cfg, nil
}

func (s *BackupService) getOrCreateStore(ctx context.Context, cfg *BackupS3Config) (BackupObjectStore, error) {
	s.storeMu.Lock()
	defer s.storeMu.Unlock()

	if s.store != nil && s.s3Cfg != nil {
		return s.store, nil
	}

	if cfg == nil {
		return nil, ErrBackupS3NotConfigured
	}

	store, err := s.storeFactory(ctx, cfg)
	if err != nil {
		return nil, err
	}
	s.store = store
	s.s3Cfg = cfg
	return store, nil
}

func (s *BackupService) buildS3Key(cfg *BackupS3Config, fileName string) string {
	prefix := strings.TrimRight(cfg.Prefix, "/")
	if prefix == "" {
		prefix = "backups"
	}
	return fmt.Sprintf("%s/%s/%s", prefix, time.Now().Format("2006/01/02"), fileName)
}

// loadRecords 加载备份记录，区分"无数据"和"数据损坏"
func (s *BackupService) loadRecords(ctx context.Context) ([]BackupRecord, error) {
	s.recordsMu.Lock()
	defer s.recordsMu.Unlock()
	return s.loadRecordsLocked(ctx)
}

// loadRecordsLocked 在已持有 recordsMu 锁的情况下加载记录
func (s *BackupService) loadRecordsLocked(ctx context.Context) ([]BackupRecord, error) {
	raw, err := s.settingRepo.GetValue(ctx, settingKeyBackupRecords)
	if err != nil && !errors.Is(err, ErrSettingNotFound) {
		return nil, fmt.Errorf("load backup records: %w", err)
	}
	if raw == "" {
		return nil, nil //nolint:nilnil // no records is a valid state
	}
	var records []BackupRecord
	if err := json.Unmarshal([]byte(raw), &records); err != nil {
		return nil, ErrBackupRecordsCorrupt
	}
	return records, nil
}

// saveRecordsLocked 在已持有 recordsMu 锁的情况下保存记录
func (s *BackupService) saveRecordsLocked(ctx context.Context, records []BackupRecord) error {
	data, err := json.Marshal(records)
	if err != nil {
		return err
	}
	return s.settingRepo.Set(ctx, settingKeyBackupRecords, string(data))
}

// saveRecord 保存单条记录（带互斥锁保护）
func (s *BackupService) saveRecord(ctx context.Context, record *BackupRecord) error {
	return s.saveRecordWithArchive(ctx, record, nil)
}

func (s *BackupService) saveRecordWithArchive(ctx context.Context, record *BackupRecord, schedule *BackupScheduleConfig) error {
	s.recordsMu.Lock()
	defer s.recordsMu.Unlock()

	records, err := s.loadRecordsLocked(ctx)
	if err != nil {
		return err
	}

	snapshot := *record
	for _, existing := range records {
		if existing.ID == record.ID && existing.MonthlyArchive != nil {
			// Preserve durable archive protection when a progress/restore writer
			// or retry holds an older record snapshot.
			snapshot.MonthlyArchive = existing.MonthlyArchive
			snapshot.ExpiresAt = ""
			break
		}
	}
	checkpoint, err := s.assignMonthlyArchive(ctx, &snapshot, schedule)
	if err != nil {
		return err
	}

	// 更新已有记录或追加
	found := false
	for i := range records {
		if records[i].ID == record.ID {
			records[i] = snapshot
			found = true
			break
		}
	}
	if !found {
		records = append(records, snapshot)
	}

	// Never silently truncate metadata for retained backups/archives.
	// Commit records and archive checkpoint together so retries cannot consume
	// a date without an archive or archive the same date repeatedly.
	if checkpoint != "" {
		data, err := json.Marshal(records)
		if err != nil {
			return err
		}
		if err := s.settingRepo.SetMultiple(ctx, map[string]string{
			settingKeyBackupRecords:           string(data),
			settingKeyBackupArchiveCheckpoint: checkpoint,
		}); err != nil {
			return err
		}
		*record = snapshot
		return nil
	}

	if err := s.saveRecordsLocked(ctx, records); err != nil {
		return err
	}
	*record = snapshot
	return nil
}

func (s *BackupService) cleanupOldBackups(ctx context.Context, schedule *BackupScheduleConfig) error {
	if schedule == nil {
		return nil
	}

	s.recordsMu.Lock()
	records, err := s.loadRecordsLocked(ctx)
	if err != nil {
		s.recordsMu.Unlock()
		return err
	}

	deleteIDs, updated, metadataChanged := planBackupRetentionCleanup(records, schedule, time.Now())
	if metadataChanged {
		if err := s.saveRecordsLocked(ctx, updated); err != nil {
			s.recordsMu.Unlock()
			return fmt.Errorf("save backup records metadata: %w", err)
		}
	}
	s.recordsMu.Unlock()

	var cleanupErr error
	deletedCount := 0
	for _, id := range deleteIDs {
		if err := s.deleteBackup(ctx, id, true); err != nil {
			if errors.Is(err, ErrBackupNotFound) || errors.Is(err, ErrRestoreInProgress) {
				continue
			}
			cleanupErr = errors.Join(cleanupErr, fmt.Errorf("backup %s: %w", id, err))
			continue
		}
		deletedCount++
	}

	if cleanupErr != nil {
		return fmt.Errorf("cleanup backup objects: %w", cleanupErr)
	}
	if deletedCount > 0 {
		logger.LegacyPrintf("service.backup", "[Backup] 自动清理了 %d 个过期备份", deletedCount)
	}
	return nil
}

func (s *BackupService) deleteS3Object(ctx context.Context, backupID, key string) error {
	s3Cfg, err := s.loadS3Config(ctx)
	if err != nil {
		return err
	}
	if s3Cfg == nil || !s3Cfg.IsConfigured() {
		return nil
	}
	objectStore, err := s.getOrCreateStore(ctx, s3Cfg)
	if err != nil {
		return err
	}
	var deleteErr error
	deletedKeys := make(map[string]struct{})
	deleteOnce := func(objKey string) {
		if objKey == "" {
			return
		}
		if _, done := deletedKeys[objKey]; done {
			return
		}
		deletedKeys[objKey] = struct{}{}
		if err := objectStore.Delete(ctx, objKey); err != nil {
			deleteErr = errors.Join(deleteErr, err)
		}
	}
	if s.backupRepo != nil {
		manifest, manifestErr := s.backupRepo.GetBackupManifest(ctx, backupID)
		if manifestErr != nil {
			return manifestErr
		}
		if manifest != nil {
			baseKey := key
			if baseKey == "" {
				baseKey = manifest.ObjectKey
			}
			parts, partsErr := s.backupRepo.ListBackupManifestParts(ctx, backupID)
			if partsErr != nil {
				return partsErr
			}
			for _, part := range parts {
				partKey := resolveBackupPartObjectKey(baseKey, part)
				if manifest.ObjectKey != "" && partKey == manifest.ObjectKey {
					partKey = BackupPartObjectKey(manifest.ObjectKey, part.PartNo)
				}
				deleteOnce(partKey)
			}
			if manifest.ObjectKey != "" && manifest.ObjectKey != key {
				deleteOnce(manifest.ObjectKey)
			}
		}
	}
	deleteOnce(key)
	return deleteErr
}
