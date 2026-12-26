package repository

import (
	"context"
	"database/sql"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

func TestOllamaCloudUsageSnapshotRepository_GetMissingReturnsNil(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	defer func() { _ = db.Close() }()

	mock.ExpectQuery(regexp.QuoteMeta("FROM ollama_cloud_usage_snapshots")).
		WithArgs(int64(9)).
		WillReturnRows(sqlmock.NewRows([]string{"account_id"}))

	repo := NewOllamaCloudUsageSnapshotRepository(db)
	snap, err := repo.Get(context.Background(), 9)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if snap != nil {
		t.Fatalf("expected nil snapshot for missing account, got %+v", snap)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestOllamaCloudUsageSnapshotRepository_CompareAndSwapInsertFromZero(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	defer func() { _ = db.Close() }()

	reset := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	fetched := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	next := &service.OllamaCloudUsageSnapshot{
		AccountID: 9,
		Status:    "ok",
		Plan:      "pro",
		FiveHour:  &service.OllamaCloudUsageWindow{UsedPercent: 42.5, ResetAt: &reset},
		FetchedAt: &fetched,
		NextDueAt: fetched.Add(15 * time.Minute),
	}

	mock.ExpectExec(regexp.QuoteMeta("ON CONFLICT (account_id) DO NOTHING")).
		WithArgs(
			int64(9), int64(1), "", "ok", "pro",
			42.5, sqlmock.AnyArg(), "",
			sql.NullFloat64{}, sqlmock.AnyArg(), "",
			sqlmock.AnyArg(), next.NextDueAt,
		).
		WillReturnResult(sqlmock.NewResult(0, 1))

	repo := NewOllamaCloudUsageSnapshotRepository(db)
	ok, err := repo.CompareAndSwap(context.Background(), 0, next)
	if err != nil {
		t.Fatalf("CompareAndSwap: %v", err)
	}
	if !ok {
		t.Fatal("expected insert CAS from generation 0 to succeed")
	}
	if next.Generation != 1 {
		t.Fatalf("expected generation 1 after insert, got %d", next.Generation)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestOllamaCloudUsageSnapshotRepository_CompareAndSwapStaleGenerationLoses(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	defer func() { _ = db.Close() }()

	next := &service.OllamaCloudUsageSnapshot{
		AccountID: 9,
		Status:    "failed",
		NextDueAt: time.Now(),
	}

	// A newer writer already moved the row to generation 4, so the update
	// guarded by expected generation 3 matches zero rows.
	mock.ExpectExec(regexp.QuoteMeta("WHERE account_id = $1 AND generation = $2")).
		WithArgs(
			int64(9), int64(3), int64(4), "", "failed", "",
			sql.NullFloat64{}, sqlmock.AnyArg(), "",
			sql.NullFloat64{}, sqlmock.AnyArg(), "",
			sql.NullTime{}, next.NextDueAt,
		).
		WillReturnResult(sqlmock.NewResult(0, 0))

	repo := NewOllamaCloudUsageSnapshotRepository(db)
	ok, err := repo.CompareAndSwap(context.Background(), 3, next)
	if err != nil {
		t.Fatalf("CompareAndSwap: %v", err)
	}
	if ok {
		t.Fatal("expected stale CAS to report false")
	}
	if next.Generation != 0 {
		t.Fatalf("stale CAS must not change generation, got %d", next.Generation)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
