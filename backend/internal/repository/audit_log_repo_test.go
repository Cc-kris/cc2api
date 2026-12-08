package repository

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func TestBuildAuditLogsWhere(t *testing.T) {
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	actorID := int64(42)
	ok := true

	where, args := buildAuditLogsWhere(&service.AuditLogFilter{
		StartTime:   &start,
		EndTime:     &end,
		ActorUserID: &actorID,
		ActorEmail:  "admin_100%",
		AuthMethod:  service.AuditAuthMethodJWT,
		Action:      "admin.settings",
		Method:      "put",
		ClientIP:    "203.0.113.10",
		Success:     &ok,
		Query:       "groups",
	})

	for _, fragment := range []string{
		"l.created_at >= $1",
		"l.created_at <= $2",
		"l.actor_user_id = $3",
		"l.actor_email ILIKE $4",
		"l.auth_method = $5",
		"l.action ILIKE $6",
		"l.method = $7",
		"l.client_ip = $8",
		"l.status_code < 400",
		"(l.path ILIKE $9 OR l.action ILIKE $9 OR l.actor_email ILIKE $9)",
	} {
		if !strings.Contains(where, fragment) {
			t.Fatalf("where clause missing %q: %s", fragment, where)
		}
	}
	if len(args) != 9 {
		t.Fatalf("expected 9 args, got %d", len(args))
	}
	if args[3] != `%admin\_100\%%` {
		t.Fatalf("expected escaped LIKE arg, got %v", args[3])
	}
	if args[6] != "PUT" {
		t.Fatalf("expected uppercased method PUT, got %v", args[6])
	}
}

func TestAuditLogRepoHelpers(t *testing.T) {
	if got := auditNullInt64Ptr(nil); got != nil {
		t.Fatalf("expected nil for nil ptr, got %v", got)
	}
	zero := int64(0)
	if got := auditNullInt64Ptr(&zero); got != nil {
		t.Fatalf("expected nil for zero ptr, got %v", got)
	}
	id := int64(99)
	if got := auditNullInt64Ptr(&id); got != int64(99) {
		t.Fatalf("expected 99, got %v", got)
	}

	if got := auditTruncateString("  hello  ", 10); got != "hello" {
		t.Fatalf("expected trimmed hello, got %q", got)
	}
	// Multi-byte UTF-8 rune truncation must not split characters.
	if got := auditTruncateString("你好世界", 6); got != "你好" {
		t.Fatalf("expected rune-safe truncation to 你好, got %q", got)
	}
}

func TestAuditLogRepo_NilDBGuards(t *testing.T) {
	repo := NewAuditLogRepository(nil)
	ctx := context.Background()

	if _, err := repo.BatchInsert(ctx, []*service.AuditLog{{Action: "a"}}); err == nil {
		t.Fatal("expected error for nil db BatchInsert")
	}
	if err := repo.Insert(ctx, &service.AuditLog{Action: "a"}); err == nil {
		t.Fatal("expected error for nil db Insert")
	}
	if _, err := repo.List(ctx, nil); err == nil {
		t.Fatal("expected error for nil db List")
	}
	if _, err := repo.GetByID(ctx, 1); err == nil {
		t.Fatal("expected error for nil db GetByID")
	}
	if _, err := repo.Count(ctx); err == nil {
		t.Fatal("expected error for nil db Count")
	}
	if err := repo.TruncateAll(ctx); err == nil {
		t.Fatal("expected error for nil db TruncateAll")
	}
	if _, err := repo.DeleteBefore(ctx, time.Now(), 100); err == nil {
		t.Fatal("expected error for nil db DeleteBefore")
	}
}
