//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type memoryBackupRepo struct {
	mu        sync.Mutex
	leases    map[string]string
	manifests map[string]BackupManifest
	parts     map[string][]BackupManifestPart
}

func newMemoryBackupRepo() *memoryBackupRepo {
	return &memoryBackupRepo{
		leases:    make(map[string]string),
		manifests: make(map[string]BackupManifest),
		parts:     make(map[string][]BackupManifestPart),
	}
}

func (r *memoryBackupRepo) AcquireBackupLease(_ context.Context, key, owner string, _ time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cur, ok := r.leases[key]; ok && cur != owner {
		return false, nil
	}
	r.leases[key] = owner
	return true, nil
}

func (r *memoryBackupRepo) RenewBackupLease(_ context.Context, key, owner string, _ time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.leases[key] == owner, nil
}

func (r *memoryBackupRepo) ReleaseBackupLease(_ context.Context, key, owner string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.leases[key] == owner {
		delete(r.leases, key)
	}
	return nil
}

func (r *memoryBackupRepo) CreateBackupManifest(_ context.Context, m BackupManifest) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.manifests[m.BackupID] = m
	return nil
}

func (r *memoryBackupRepo) UpdateBackupManifest(_ context.Context, id, status string, size int64, sha string, msg *string, completed *time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.manifests[id]
	m.BackupID = id
	m.Status = status
	m.TotalSizeBytes = size
	m.SHA256 = sha
	m.ErrorMessage = msg
	m.CompletedAt = completed
	r.manifests[id] = m
	return nil
}

func (r *memoryBackupRepo) GetBackupManifest(_ context.Context, id string) (*BackupManifest, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	m, ok := r.manifests[id]
	if !ok {
		return nil, nil
	}
	copyM := m
	return &copyM, nil
}

func (r *memoryBackupRepo) UpsertBackupManifestPart(_ context.Context, p BackupManifestPart) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.parts[p.BackupID]
	for i := range list {
		if list[i].PartNo == p.PartNo {
			list[i] = p
			r.parts[p.BackupID] = list
			return nil
		}
	}
	r.parts[p.BackupID] = append(list, p)
	return nil
}

func (r *memoryBackupRepo) ListBackupManifestParts(_ context.Context, id string) ([]BackupManifestPart, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]BackupManifestPart, len(r.parts[id]))
	copy(out, r.parts[id])
	return out, nil
}

type failingArchiveSettingRepo struct {
	*mockSettingRepo
	failSetMultiple bool
	getValueErr     error
}

func (r *failingArchiveSettingRepo) GetValue(ctx context.Context, key string) (string, error) {
	if r.getValueErr != nil {
		return "", r.getValueErr
	}
	return r.mockSettingRepo.GetValue(ctx, key)
}

func (r *failingArchiveSettingRepo) SetMultiple(ctx context.Context, values map[string]string) error {
	if r.failSetMultiple {
		return errors.New("injected atomic save failure")
	}
	return r.mockSettingRepo.SetMultiple(ctx, values)
}

func archiveSchedule(days ...int) *BackupScheduleConfig {
	return &BackupScheduleConfig{
		CronExpr:    "CRON_TZ=UTC 0 4 * * *",
		RetainDays:  14,
		RetainCount: 3,
		MonthlyArchive: &BackupMonthlyArchiveConfig{
			Enabled:     true,
			Days:        days,
			RetainCount: 12,
		},
	}
}

func archiveRecord(id, started string) *BackupRecord {
	return &BackupRecord{
		ID:          id,
		Status:      "completed",
		TriggeredBy: "scheduled",
		StartedAt:   started,
		ExpiresAt:   "2099-01-01T00:00:00Z",
		S3Key:       "backups/" + id + ".sql.gz",
	}
}

func TestBackupRetention_ValidationAndDefaultSchedule(t *testing.T) {
	for _, cfg := range []BackupScheduleConfig{
		{RetainDays: -1},
		{RetainCount: -1},
		{MonthlyArchive: &BackupMonthlyArchiveConfig{Enabled: true, Days: []int{}}},
		{MonthlyArchive: &BackupMonthlyArchiveConfig{Days: []int{0}}},
		{MonthlyArchive: &BackupMonthlyArchiveConfig{Days: []int{32}}},
		{MonthlyArchive: &BackupMonthlyArchiveConfig{RetainCount: -1}},
	} {
		require.Error(t, validateBackupRetention(&cfg))
	}

	// Omitting Days when Enabled defaults to day 1 (first successful scheduled backup per month).
	defaultDaysCfg := BackupScheduleConfig{
		MonthlyArchive: &BackupMonthlyArchiveConfig{Enabled: true, RetainCount: 12},
	}
	require.NoError(t, validateBackupRetention(&defaultDaysCfg))
	require.Equal(t, []int{1}, defaultDaysCfg.MonthlyArchive.Days)

	repo := newMockSettingRepo()
	svc := newTestBackupService(repo, &mockDumper{}, newMockObjectStore())

	// Default schedule returns monthly_archive disabled with RetainCount=12.
	def, err := svc.GetSchedule(context.Background())
	require.NoError(t, err)
	require.NotNil(t, def.MonthlyArchive)
	require.False(t, def.MonthlyArchive.Enabled)
	require.Equal(t, 12, def.MonthlyArchive.RetainCount)

	cfg := archiveSchedule(15, 1, 15)
	cfg.RetainDays, cfg.RetainCount = 0, 0
	cfg.MonthlyArchive.IncludeMonthEnd = true
	cfg.MonthlyArchive.RetainCount = 17
	saved, err := svc.UpdateSchedule(context.Background(), *cfg)
	require.NoError(t, err)
	require.Equal(t, []int{1, 15}, saved.MonthlyArchive.Days)

	loaded, err := svc.GetSchedule(context.Background())
	require.NoError(t, err)
	require.Equal(t, saved, loaded)
	require.Zero(t, loaded.RetainDays)
	require.Zero(t, loaded.RetainCount)
}

func TestBackupRetention_MonthEndAndLeapYears(t *testing.T) {
	for _, tc := range []struct{ date, end string }{
		{"2026-02-01", "2026-02-28"},
		{"2028-02-01", "2028-02-29"},
		{"2026-04-01", "2026-04-30"},
	} {
		t.Run(tc.date, func(t *testing.T) {
			at, err := time.Parse(time.DateOnly, tc.date)
			require.NoError(t, err)
			cfg := &BackupMonthlyArchiveConfig{Days: []int{30, 31}, IncludeMonthEnd: true}
			require.Equal(t, []string{tc.end}, monthlyArchiveDates(at, cfg))
		})
	}
}

func TestBackupRetention_CrossMonthFirstScheduledMarkedAndOrdinaryCleanupSkipsArchive(t *testing.T) {
	// AC31: monthly archive retain_count=12, ordinary retain_count=3,
	// 5 scheduled backups across 2 months -> first successful backup each month is marked archive
	// and never pruned by ordinary cleanup; pruning archives deletes manifest parts + aggregate object.
	repo := newMockSettingRepo()
	seedS3Config(t, repo)
	store := newMockObjectStore()
	backupRepo := newMemoryBackupRepo()
	svc := newTestBackupService(repo, &mockDumper{}, store)
	svc.backupRepo = backupRepo

	ctx := context.Background()
	cfg := archiveSchedule(1)
	cfg.RetainDays = 3650
	cfg.RetainCount = 3
	cfg.MonthlyArchive.RetainCount = 12

	// Failed & manual backups must NOT be marked as archive.
	failed := archiveRecord("failed-m1", "2026-08-01T04:00:00Z")
	failed.Status = "failed"
	require.NoError(t, svc.saveRecordWithArchive(ctx, failed, cfg))
	require.Nil(t, failed.MonthlyArchive)

	manual := archiveRecord("manual-m1", "2026-08-01T05:00:00Z")
	manual.TriggeredBy = "manual"
	require.NoError(t, svc.saveRecordWithArchive(ctx, manual, cfg))
	require.Nil(t, manual.MonthlyArchive)

	seedManifested := func(rec *BackupRecord) {
		store.objects[rec.S3Key] = []byte("agg-" + rec.ID)
		part1 := rec.S3Key + ".part-00001"
		part2 := rec.S3Key + ".part-00002"
		store.objects[part1] = []byte("p1-" + rec.ID)
		store.objects[part2] = []byte("p2-" + rec.ID)
		require.NoError(t, backupRepo.CreateBackupManifest(ctx, BackupManifest{
			BackupID:  rec.ID,
			Status:    "completed",
			ObjectKey: rec.S3Key,
		}))
		require.NoError(t, backupRepo.UpsertBackupManifestPart(ctx, BackupManifestPart{
			BackupID:  rec.ID,
			PartNo:    1,
			ObjectKey: part1,
			Status:    "completed",
		}))
		require.NoError(t, backupRepo.UpsertBackupManifestPart(ctx, BackupManifestPart{
			BackupID:  rec.ID,
			PartNo:    2,
			ObjectKey: part2,
			Status:    "completed",
		}))
	}

	// 5 scheduled backups across August & September 2026:
	runs := []struct {
		id          string
		started     string
		wantArchive bool
		wantMonth   string
	}{
		{"aug-1", "2026-08-02T04:00:00Z", true, "2026-08"},
		{"aug-2", "2026-08-10T04:00:00Z", false, ""},
		{"aug-3", "2026-08-20T04:00:00Z", false, ""},
		{"sep-1", "2026-09-01T04:00:00Z", true, "2026-09"},
		{"sep-2", "2026-09-05T04:00:00Z", false, ""},
		{"sep-3", "2026-09-10T04:00:00Z", false, ""},
	}
	for _, run := range runs {
		rec := archiveRecord(run.id, run.started)
		seedManifested(rec)
		require.NoError(t, svc.saveRecordWithArchive(ctx, rec, cfg))
		if run.wantArchive {
			require.NotNil(t, rec.MonthlyArchive, run.id)
			require.Equal(t, run.wantMonth, rec.MonthlyArchive.Month)
			require.NotEmpty(t, rec.MonthlyArchive.MarkedAt)
			require.Empty(t, rec.ExpiresAt)
		} else {
			require.Nil(t, rec.MonthlyArchive, run.id)
		}
	}

	// Ordinary cleanup (retain_count=3) deletes aug-2 (4th ordinary, oldest of aug-2,aug-3,sep-2,sep-3,manual-m1)
	// and manual-m1, while keeping BOTH monthly archives aug-1 and sep-1 untouched!
	require.NoError(t, svc.cleanupOldBackups(ctx, cfg))
	for _, kept := range []string{"aug-1", "sep-1", "aug-3", "sep-2", "sep-3"} {
		_, err := svc.GetBackupRecord(ctx, kept)
		require.NoError(t, err, "expected %s to remain", kept)
	}
	_, err := svc.GetBackupRecord(ctx, "aug-2")
	require.ErrorIs(t, err, ErrBackupNotFound)
	require.NotContains(t, store.objects, "backups/aug-2.sql.gz")
	require.NotContains(t, store.objects, "backups/aug-2.sql.gz.part-00001")
	require.NotContains(t, store.objects, "backups/aug-2.sql.gz.part-00002")

	// Direct DeleteBackup protects archived backups; DeleteArchivedBackup deletes manifest parts + S3 object.
	require.ErrorIs(t, svc.DeleteBackup(ctx, "aug-1"), ErrBackupArchiveProtected)

	// Tightening archive retain_count to 1 prunes aug-1 via DeleteBackup path (removing manifest parts + aggregate object).
	cfg.MonthlyArchive.RetainCount = 1
	require.NoError(t, svc.cleanupOldBackups(ctx, cfg))
	_, err = svc.GetBackupRecord(ctx, "aug-1")
	require.ErrorIs(t, err, ErrBackupNotFound)
	require.NotContains(t, store.objects, "backups/aug-1.sql.gz")
	require.NotContains(t, store.objects, "backups/aug-1.sql.gz.part-00001")
	require.NotContains(t, store.objects, "backups/aug-1.sql.gz.part-00002")

	sep1, err := svc.GetBackupRecord(ctx, "sep-1")
	require.NoError(t, err)
	require.Equal(t, 1, sep1.MonthlyArchive.RetainCount)
}

func TestBackupRetention_DisabledRuleDoesNotMutateExistingArchives(t *testing.T) {
	// AC32 (8f8358cc6): disabling monthly archive leaves existing archive records and their retain_count untouched.
	repo := newMockSettingRepo()
	seedS3Config(t, repo)
	store := newMockObjectStore()
	svc := newTestBackupService(repo, &mockDumper{}, store)
	ctx := context.Background()

	for id, started := range map[string]string{
		"newest": "2026-09-16T04:00:00Z",
		"middle": "2026-08-16T04:00:00Z",
		"oldest": "2026-07-16T04:00:00Z",
	} {
		rec := archiveRecord(id, started)
		rec.MonthlyArchive = &BackupMonthlyArchive{
			Month:       started[:7],
			MarkedAt:    started,
			Dates:       []string{started[:10]},
			RetainCount: 2,
		}
		store.objects[rec.S3Key] = []byte(id)
		require.NoError(t, svc.saveRecord(ctx, rec))
	}

	// Disabled schedule carries RetainCount=1; must NOT overwrite existing RetainCount=2 on newest/middle.
	cfg := &BackupScheduleConfig{
		RetainDays:     14,
		RetainCount:    10,
		MonthlyArchive: &BackupMonthlyArchiveConfig{Enabled: false, Days: []int{1}, RetainCount: 1},
	}
	require.NoError(t, svc.cleanupOldBackups(ctx, cfg))

	for _, id := range []string{"newest", "middle"} {
		rec, err := svc.GetBackupRecord(ctx, id)
		require.NoError(t, err, id)
		require.NotNil(t, rec.MonthlyArchive)
		require.Equal(t, 2, rec.MonthlyArchive.RetainCount, id)
		require.Contains(t, store.objects, rec.S3Key)
	}
	// Existing persisted RetainCount=2 still prunes the 3rd archive ("oldest").
	_, err := svc.GetBackupRecord(ctx, "oldest")
	require.ErrorIs(t, err, ErrBackupNotFound)
	require.NotContains(t, store.objects, "backups/oldest.sql.gz")

	// Re-enabling monthly archive applies the new RetainCount=1.
	cfg.MonthlyArchive.Enabled = true
	require.NoError(t, svc.cleanupOldBackups(ctx, cfg))
	newest, err := svc.GetBackupRecord(ctx, "newest")
	require.NoError(t, err)
	require.Equal(t, 1, newest.MonthlyArchive.RetainCount)
	_, err = svc.GetBackupRecord(ctx, "middle")
	require.ErrorIs(t, err, ErrBackupNotFound)
}

func TestBackupRetention_PermanentArchiveAndOver100Discoverable(t *testing.T) {
	repo := newMockSettingRepo()
	seedS3Config(t, repo)
	store := newMockObjectStore()
	svc := newTestBackupService(repo, &mockDumper{}, store)
	ctx := context.Background()

	for i := range 105 {
		rec := archiveRecord(fmt.Sprintf("arch-%03d", i), "2020-01-01T00:00:00Z")
		rec.MonthlyArchive = &BackupMonthlyArchive{Month: "2020-01", RetainCount: 0}
		require.NoError(t, svc.saveRecord(ctx, rec))
	}
	require.NoError(t, svc.cleanupOldBackups(ctx, &BackupScheduleConfig{
		RetainDays:     1,
		RetainCount:    1,
		MonthlyArchive: &BackupMonthlyArchiveConfig{Enabled: true, Days: []int{1}, RetainCount: 2},
	}))

	records, err := svc.ListBackups(ctx)
	require.NoError(t, err)
	require.Len(t, records, 105)
}

func TestBackupRetention_PersistenceFailuresFailClosedAndScheduledLeasePreserved(t *testing.T) {
	// Fail-closed on atomic checkpoint write failure.
	baseRepo := newMockSettingRepo()
	seedS3Config(t, baseRepo)
	failRepo := &failingArchiveSettingRepo{mockSettingRepo: baseRepo, failSetMultiple: true}
	store := newMockObjectStore()
	svc := newTestBackupService(baseRepo, &mockDumper{dumpData: []byte("backup")}, store)
	svc.settingRepo = failRepo
	ctx := context.Background()

	rec := archiveRecord("new", "2026-09-01T04:00:00Z")
	cfg := archiveSchedule(1)
	require.Error(t, svc.saveRecordWithArchive(ctx, rec, cfg))
	require.Nil(t, rec.MonthlyArchive, "failed commit must not mutate caller record")
	require.Empty(t, baseRepo.data[settingKeyBackupArchiveCheckpoint])

	failRepo.failSetMultiple = false
	require.NoError(t, svc.saveRecordWithArchive(ctx, rec, cfg))
	require.NotNil(t, rec.MonthlyArchive)

	// AC64: DB lease lock prevents concurrent scheduled backup across instances.
	backupRepo := newMemoryBackupRepo()
	svc1 := newTestBackupService(baseRepo, &mockDumper{dumpData: []byte("backup")}, store)
	svc1.backupRepo = backupRepo
	ok, err := backupRepo.AcquireBackupLease(ctx, "scheduled-backup", "other-owner", time.Now().Add(time.Hour))
	require.NoError(t, err)
	require.True(t, ok)

	rawCfg, err := json.Marshal(archiveSchedule(time.Now().UTC().Day()))
	require.NoError(t, err)
	require.NoError(t, baseRepo.Set(ctx, settingKeyBackupSchedule, string(rawCfg)))

	before, err := svc1.ListBackups(ctx)
	require.NoError(t, err)
	svc1.runScheduledBackup()
	after, err := svc1.ListBackups(ctx)
	require.NoError(t, err)
	require.Len(t, after, len(before), "peer holding scheduled-backup lease must block duplicate scheduled run")
}

func TestBackupRetention_MultipartCleanupDeletesNewAndLegacyPartKeys(t *testing.T) {
	// P1-4: Verify both newly uploaded manifests (storing .part-XXXXX) and legacy manifests
	// (storing base key or empty ObjectKey) delete every S3 part object and leave zero orphans.
	ctx := context.Background()
	repo := newMockSettingRepo()
	seedS3Config(t, repo)
	store := newMockObjectStore()
	backupRepo := newMemoryBackupRepo()
	svc := newTestBackupService(repo, &mockDumper{dumpData: []byte("select 1;")}, store)
	svc.backupRepo = backupRepo

	// 1. Real uploadManifested path: manifest part stores actual .part-00001 key, delete removes all S3 objects.
	created, err := svc.CreateBackup(ctx, "manual", 14)
	require.NoError(t, err)
	parts, err := backupRepo.ListBackupManifestParts(ctx, created.ID)
	require.NoError(t, err)
	require.Len(t, parts, 1)
	require.Equal(t, BackupPartObjectKey(created.S3Key, 1), parts[0].ObjectKey)
	require.Contains(t, store.objects, created.S3Key)
	require.Contains(t, store.objects, BackupPartObjectKey(created.S3Key, 1))

	require.NoError(t, svc.DeleteBackup(ctx, created.ID))
	require.Empty(t, store.objects, "new manifest delete must remove both aggregate key and .part-00001")

	// 2. Legacy manifest where part.ObjectKey == baseKey (pre-fix bug) AND empty ObjectKey:
	legacyBase := "backups/2026/09/legacy.sql.gz"
	legacyRec := &BackupRecord{
		ID:          "legacy-1",
		Status:      "completed",
		TriggeredBy: "scheduled",
		StartedAt:   "2026-07-01T04:00:00Z",
		S3Key:       legacyBase,
		MonthlyArchive: &BackupMonthlyArchive{
			Month:       "2026-07",
			Dates:       []string{"2026-07-01"},
			RetainCount: 1,
		},
	}
	require.NoError(t, svc.saveRecord(ctx, legacyRec))
	require.NoError(t, backupRepo.CreateBackupManifest(ctx, BackupManifest{
		BackupID:  legacyRec.ID,
		Status:    "complete",
		ObjectKey: legacyBase,
	}))
	// Part 1 simulates legacy bug (ObjectKey == baseKey); Part 2 simulates empty ObjectKey.
	require.NoError(t, backupRepo.UpsertBackupManifestPart(ctx, BackupManifestPart{
		BackupID:  legacyRec.ID,
		PartNo:    1,
		ObjectKey: legacyBase,
		Status:    "complete",
	}))
	require.NoError(t, backupRepo.UpsertBackupManifestPart(ctx, BackupManifestPart{
		BackupID:  legacyRec.ID,
		PartNo:    2,
		ObjectKey: "",
		Status:    "complete",
	}))
	store.objects[legacyBase] = []byte("agg")
	store.objects[BackupPartObjectKey(legacyBase, 1)] = []byte("part1")
	store.objects[BackupPartObjectKey(legacyBase, 2)] = []byte("part2")

	// Newer archive forces legacy-1 to be pruned by cleanupOldBackups.
	newerRec := &BackupRecord{
		ID:          "newer-1",
		Status:      "completed",
		TriggeredBy: "scheduled",
		StartedAt:   "2026-09-01T04:00:00Z",
		S3Key:       "backups/2026/09/newer.sql.gz",
		MonthlyArchive: &BackupMonthlyArchive{
			Month:       "2026-09",
			Dates:       []string{"2026-09-01"},
			RetainCount: 1,
		},
	}
	require.NoError(t, svc.saveRecord(ctx, newerRec))

	require.NoError(t, svc.cleanupOldBackups(ctx, &BackupScheduleConfig{
		RetainDays:     14,
		RetainCount:    10,
		MonthlyArchive: &BackupMonthlyArchiveConfig{Enabled: true, Days: []int{1}, RetainCount: 1},
	}))

	_, err = svc.GetBackupRecord(ctx, legacyRec.ID)
	require.ErrorIs(t, err, ErrBackupNotFound)
	require.NotContains(t, store.objects, legacyBase)
	require.NotContains(t, store.objects, BackupPartObjectKey(legacyBase, 1), "legacy part 1 with ObjectKey==baseKey must not be orphaned")
	require.NotContains(t, store.objects, BackupPartObjectKey(legacyBase, 2), "legacy part 2 with empty ObjectKey must not be orphaned")
}
