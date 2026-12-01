//go:build integration

package repository

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestV06T02SeedaceVideoHistoryIsolationOnRealPostgres(t *testing.T) {
	ctx := context.Background()
	client, db := isolatedSuiteDB(t)
	userA := mustCreateUser(t, client, &service.User{Email: "seedace-history-a@example.invalid"})
	userB := mustCreateUser(t, client, &service.User{Email: "seedace-history-b@example.invalid"})
	require.NotEqual(t, userA.ID, userB.ID)

	const sharedSessionID = "v06t02-shared-session"
	svc := service.NewSeedaceVideoHistoryService(client)
	firstA := []service.SeedaceVideoHistoryMessage{{ID: "a-m1", Role: "user", Content: "prompt from A"}}
	firstB := []service.SeedaceVideoHistoryMessage{{ID: "b-m1", Role: "user", Content: "prompt from B"}}
	updatedA := []service.SeedaceVideoHistoryMessage{
		firstA[0],
		{ID: "a-m2", Role: "assistant", Content: "result for A", Status: "completed", TaskID: "a-task"},
	}

	assertRecord := func(record service.SeedaceVideoHistoryRecord, summary string, count int, messages []service.SeedaceVideoHistoryMessage) {
		t.Helper()
		require.Equal(t, sharedSessionID, record.SessionID)
		require.Equal(t, summary, record.Summary)
		require.Equal(t, count, record.GenerationCount)
		require.Equal(t, messages, record.Messages)
		require.False(t, record.UpdatedAt.IsZero())
	}
	upsert := func(userID int64, summary string, count int, messages []service.SeedaceVideoHistoryMessage) {
		t.Helper()
		record, err := svc.Upsert(ctx, service.UpsertSeedaceVideoHistoryInput{
			UserID: userID, SessionID: sharedSessionID, Summary: summary,
			GenerationCount: count, Messages: messages,
		})
		require.NoError(t, err)
		require.NotNil(t, record)
		assertRecord(*record, summary, count, messages)
	}
	assertList := func(svc *service.SeedaceVideoHistoryService, userID int64, summary string, count int, messages []service.SeedaceVideoHistoryMessage) {
		t.Helper()
		records, err := svc.List(ctx, userID, 20)
		require.NoError(t, err)
		require.Len(t, records, 1)
		assertRecord(records[0], summary, count, messages)
	}

	// Two users may use the same session ID; the conflict target must include user_id.
	upsert(userA.ID, "A first summary", 1, firstA)
	upsert(userB.ID, "B first summary", 1, firstB)
	assertList(svc, userA.ID, "A first summary", 1, firstA)
	assertList(svc, userB.ID, "B first summary", 1, firstB)
	upsert(userA.ID, "A updated summary", 2, updatedA)

	// Recreate the service without closing the SQL pool owned by the harness.
	freshSvc := service.NewSeedaceVideoHistoryService(client)
	assertList(freshSvc, userA.ID, "A updated summary", 2, updatedA)
	assertList(freshSvc, userB.ID, "B first summary", 1, firstB)
	var rowCount int
	require.NoError(t, db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM seedace_video_session_histories WHERE session_id = $1
	`, sharedSessionID).Scan(&rowCount))
	require.Equal(t, 2, rowCount)
}
