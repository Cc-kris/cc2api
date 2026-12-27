package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/robfig/cron/v3"
)

const (
	settingKeyBackupArchiveCheckpoint      = "backup_monthly_archive_checkpoint"
	defaultBackupMonthlyArchiveRetainCount = 12
)

// BackupMonthlyArchiveConfig configures monthly archive marking and independent retention.
type BackupMonthlyArchiveConfig struct {
	Enabled         bool  `json:"enabled"`
	Days            []int `json:"days"`
	IncludeMonthEnd bool  `json:"include_month_end"`
	RetainCount     int   `json:"retain_count"` // 0 = permanent; positive = finite archive pool size.
}

// BackupMonthlyArchive records monthly archive metadata on a BackupRecord.
type BackupMonthlyArchive struct {
	Month       string   `json:"month,omitempty"`
	MarkedAt    string   `json:"marked_at,omitempty"`
	Dates       []string `json:"dates,omitempty"` // Deduplicated target dates covered by this backup.
	RetainCount int      `json:"retain_count"`    // 0 is permanent and never implicitly downgraded.
}

func validateBackupRetention(cfg *BackupScheduleConfig) error {
	if cfg == nil {
		return nil
	}
	if cfg.RetainDays < 0 || cfg.RetainCount < 0 {
		return infraerrors.BadRequest("INVALID_BACKUP_RETENTION", "backup retention must not be negative")
	}
	archive := cfg.MonthlyArchive
	if archive == nil {
		return nil
	}
	if archive.RetainCount < 0 || len(archive.Days) > 31 {
		return infraerrors.BadRequest("INVALID_MONTHLY_ARCHIVE", "invalid archive retention or dates")
	}
	seen := make(map[int]bool, len(archive.Days))
	days := make([]int, 0, len(archive.Days))
	for _, day := range archive.Days {
		if day < 1 || day > 31 {
			return infraerrors.BadRequest("INVALID_MONTHLY_ARCHIVE", "archive dates must be between 1 and 31")
		}
		if !seen[day] {
			days = append(days, day)
			seen[day] = true
		}
	}
	sort.Ints(days)
	if archive.Enabled && len(days) == 0 && !archive.IncludeMonthEnd {
		// Distinguish an omitted `days` field (default to day 1 = first successful
		// scheduled backup of each month) from an explicit empty array `[]` sent by
		// a client that unchecked all archive dates.
		if archive.Days == nil {
			days = []int{1}
		} else {
			return infraerrors.BadRequest("INVALID_MONTHLY_ARCHIVE", "select at least one archive date")
		}
	}
	archive.Days = days
	return nil
}

// assignMonthlyArchive runs under recordsMu and only for a completed scheduled
// backup. Successful processing advances a durable date checkpoint even when no
// date is due, so removing a record or reducing retention cannot reset it.
func (s *BackupService) assignMonthlyArchive(ctx context.Context, record *BackupRecord, schedule *BackupScheduleConfig) (string, error) {
	if record.Status != "completed" || record.TriggeredBy != "scheduled" || record.MonthlyArchive != nil ||
		schedule == nil || schedule.MonthlyArchive == nil || !schedule.MonthlyArchive.Enabled {
		return "", nil
	}
	scheduleCopy := *schedule
	archiveCopy := *schedule.MonthlyArchive
	if archiveCopy.Days != nil {
		archiveCopy.Days = append([]int(nil), archiveCopy.Days...)
	}
	scheduleCopy.MonthlyArchive = &archiveCopy
	if err := validateBackupRetention(&scheduleCopy); err != nil {
		return "", err
	}

	startedAt, err := time.Parse(time.RFC3339, record.StartedAt)
	if err != nil {
		return "", fmt.Errorf("parse archive backup start: %w", err)
	}

	location := startedAt.Location()
	if scheduleCopy.CronExpr != "" {
		parser := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)
		spec, err := parser.Parse(scheduleCopy.CronExpr)
		if err != nil {
			return "", fmt.Errorf("parse archive schedule: %w", err)
		}
		if parsed, ok := spec.(*cron.SpecSchedule); ok && parsed.Location != nil {
			location = parsed.Location
		}
	}

	startedAt = startedAt.In(location)
	today := startedAt.Format(time.DateOnly)
	checkpoint, err := s.settingRepo.GetValue(ctx, settingKeyBackupArchiveCheckpoint)
	if err != nil && !errors.Is(err, ErrSettingNotFound) {
		return "", fmt.Errorf("load archive checkpoint: %w", err)
	}
	if checkpoint != "" {
		if _, err := time.Parse(time.DateOnly, checkpoint); err != nil {
			return "", infraerrors.InternalServer("BACKUP_ARCHIVE_CHECKPOINT_CORRUPT", "archive checkpoint data is corrupted")
		}
		if checkpoint >= today {
			return "", nil
		}
	}

	dates := monthlyArchiveDates(startedAt, scheduleCopy.MonthlyArchive)
	var due []string
	for _, date := range dates {
		if date > checkpoint && date <= today {
			due = append(due, date)
		}
	}
	if len(due) > 0 {
		record.MonthlyArchive = &BackupMonthlyArchive{
			Month:       startedAt.Format("2006-01"),
			MarkedAt:    time.Now().UTC().Format(time.RFC3339),
			Dates:       due,
			RetainCount: scheduleCopy.MonthlyArchive.RetainCount,
		}
		record.ExpiresAt = ""
	}
	return today, nil
}

func monthlyArchiveDates(at time.Time, cfg *BackupMonthlyArchiveConfig) []string {
	lastDay := time.Date(at.Year(), at.Month()+1, 0, 0, 0, 0, 0, at.Location()).Day()
	unique := make(map[int]bool)
	for _, day := range cfg.Days {
		unique[min(day, lastDay)] = true
	}
	if cfg.IncludeMonthEnd {
		unique[lastDay] = true
	}
	dates := make([]string, 0, len(unique))
	for day := range unique {
		dates = append(dates, time.Date(at.Year(), at.Month(), day, 0, 0, 0, 0, at.Location()).Format(time.DateOnly))
	}
	sort.Strings(dates)
	return dates
}

func backupStartedAfter(a, b BackupRecord) bool {
	left, leftErr := time.Parse(time.RFC3339, a.StartedAt)
	right, rightErr := time.Parse(time.RFC3339, b.StartedAt)
	if leftErr == nil && rightErr == nil && !left.Equal(right) {
		return left.After(right)
	}
	if a.StartedAt != b.StartedAt {
		return a.StartedAt > b.StartedAt
	}
	return a.ID > b.ID
}

// planBackupRetentionCleanup evaluates ordinary and monthly-archive retention pools
// independently. It returns the record IDs eligible for deletion, the updated full
// record slice (reflecting any finite archive retain_count sync while enabled), and
// whether any record metadata changed.
//
// Invariants:
//   - Archived backups are never counted in or pruned by ordinary RetainDays/RetainCount.
//   - Disabling MonthlyArchive does not mutate existing archive records or their retain_count.
//   - Permanent archives (RetainCount == 0) are never pruned or downgraded.
//   - Running backups and backups with RestoreStatus == "running" are never pruned.
func planBackupRetentionCleanup(records []BackupRecord, schedule *BackupScheduleConfig, now time.Time) (deleteIDs []string, updated []BackupRecord, metadataChanged bool) {
	if schedule == nil || len(records) == 0 {
		return nil, records, false
	}

	sorted := make([]BackupRecord, len(records))
	for i := range records {
		sorted[i] = records[i]
		if records[i].MonthlyArchive != nil {
			archiveCopy := *records[i].MonthlyArchive
			if records[i].MonthlyArchive.Dates != nil {
				archiveCopy.Dates = append([]string(nil), records[i].MonthlyArchive.Dates...)
			}
			sorted[i].MonthlyArchive = &archiveCopy
		}
	}
	sort.Slice(sorted, func(i, j int) bool {
		return backupStartedAfter(sorted[i], sorted[j])
	})

	ordinaryCount, archiveCount := 0, 0
	for i := range sorted {
		r := &sorted[i]
		if r.Status != "completed" {
			continue
		}

		shouldDelete := false
		if r.MonthlyArchive != nil {
			if r.MonthlyArchive.RetainCount > 0 {
				archiveCount++
				// A new finite limit applies to the finite archive pool only while the
				// rule is enabled; a disabled rule leaves every archive on its persisted
				// policy (8f8358cc6). Permanent archives remain protected forever.
				if cfg := schedule.MonthlyArchive; cfg != nil && cfg.Enabled && cfg.RetainCount > 0 && cfg.RetainCount != r.MonthlyArchive.RetainCount {
					r.MonthlyArchive.RetainCount = cfg.RetainCount
					metadataChanged = true
				}
				shouldDelete = archiveCount > r.MonthlyArchive.RetainCount
			}
		} else {
			ordinaryCount++

			if schedule.RetainCount > 0 && ordinaryCount > schedule.RetainCount {
				shouldDelete = true
			}
			if schedule.RetainDays > 0 && r.StartedAt != "" {
				startedAt, err := time.Parse(time.RFC3339, r.StartedAt)
				if err == nil && now.After(startedAt.AddDate(0, 0, schedule.RetainDays)) {
					shouldDelete = true
				}
			}
		}

		if shouldDelete && r.RestoreStatus != "running" {
			deleteIDs = append(deleteIDs, r.ID)
		}
	}

	return deleteIDs, sorted, metadataChanged
}
