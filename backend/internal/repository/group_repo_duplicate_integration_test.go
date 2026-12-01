//go:build integration

package repository

import (
	"context"
	"crypto/sha256"
	"fmt"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func dupTestSourceGroup(t *testing.T, client *dbent.Client, name string) *dbent.Group {
	t.Helper()
	g, err := client.Group.Create().
		SetName(name).
		SetPlatform("openai").
		SetStatus("active").
		SetVideoModelPrices(map[string]map[string]float64{"grok": {"480p": 0.1}}).
		Save(context.Background())
	require.NoError(t, err)
	return g
}

func dupTestAccount(t *testing.T, client *dbent.Client, name, accountType string, deleted bool) int64 {
	t.Helper()
	b := client.Account.Create().
		SetName(name).
		SetPlatform("openai").
		SetType(accountType).
		SetStatus("active")
	if deleted {
		b = b.SetDeletedAt(time.Now())
	}
	a, err := b.Save(context.Background())
	require.NoError(t, err)
	return a.ID
}

func dupTestBind(t *testing.T, client *dbent.Client, accountID, groupID int64, priority int) {
	t.Helper()
	_, err := client.ExecContext(context.Background(),
		`INSERT INTO account_groups (account_id, group_id, priority) VALUES ($1, $2, $3)`,
		accountID, groupID, priority)
	require.NoError(t, err)
}

func dupTestCopy(name string, requireOAuth bool) *service.Group {
	return &service.Group{
		Name:                name,
		Platform:            "openai",
		Status:              "inactive",
		RateMultiplier:      1,
		SubscriptionType:    "standard",
		DefaultValidityDays: 30,
		ImageRateMultiplier: 1,
		VideoRateMultiplier: 1,
		RequireOAuthOnly:    requireOAuth,
		VideoModelPrices:    map[string]map[string]float64{"grok": {"480p": 0.1}},
	}
}

func dupTestCount(t *testing.T, client *dbent.Client, query string, args ...any) int {
	t.Helper()
	rows, err := client.QueryContext(context.Background(), query, args...)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	require.True(t, rows.Next())
	var n int
	require.NoError(t, rows.Scan(&n))
	return n
}

func TestCreateFromSourceCopiesEligibleBindingsWithPriority(t *testing.T) {
	client, db := isolatedSuiteDB(t)
	ctx := context.Background()
	src := dupTestSourceGroup(t, client, fmt.Sprintf("dup-src-%s", t.Name()))
	apikey := dupTestAccount(t, client, "k1", service.AccountTypeAPIKey, false)
	oauth := dupTestAccount(t, client, "o1", service.AccountTypeOAuth, false)
	deleted := dupTestAccount(t, client, "d1", service.AccountTypeOAuth, true)
	dupTestBind(t, client, apikey, src.ID, 10)
	dupTestBind(t, client, oauth, src.ID, 20)
	dupTestBind(t, client, deleted, src.ID, 30)

	copyAll := dupTestCopy(fmt.Sprintf("dup-all-%s", t.Name()), false)
	repo := NewGroupRepository(client, db).(*groupRepository)
	require.NoError(t, repo.CreateFromSource(ctx, copyAll, src.ID))
	require.Equal(t, int64(2), copyAll.AccountCount, "soft-deleted account must be skipped")
	require.Equal(t, 1, dupTestCount(t, client,
		`SELECT COUNT(*) FROM account_groups WHERE group_id=$1 AND account_id=$2 AND priority=10`, copyAll.ID, apikey))
	require.Equal(t, 1, dupTestCount(t, client,
		`SELECT COUNT(*) FROM account_groups WHERE group_id=$1 AND account_id=$2 AND priority=20`, copyAll.ID, oauth))

	copyOAuth := dupTestCopy(fmt.Sprintf("dup-oauth-%s", t.Name()), true)
	require.NoError(t, repo.CreateFromSource(ctx, copyOAuth, src.ID))
	require.Equal(t, int64(1), copyOAuth.AccountCount, "api-key accounts must be skipped when OAuth-only")
	require.Equal(t, 0, dupTestCount(t, client,
		`SELECT COUNT(*) FROM account_groups WHERE group_id=$1 AND account_id=$2`, copyOAuth.ID, apikey))
}

func TestCreateFromSourceRollsBackOnNameConflict(t *testing.T) {
	client, db := isolatedSuiteDB(t)
	ctx := context.Background()
	name := fmt.Sprintf("dup-conflict-%s", t.Name())
	src := dupTestSourceGroup(t, client, name)
	before := dupTestCount(t, client, `SELECT COUNT(*) FROM scheduler_outbox WHERE group_id=$1`, src.ID)

	repo := NewGroupRepository(client, db).(*groupRepository)
	err := repo.CreateFromSource(ctx, dupTestCopy(name, false), src.ID)
	require.ErrorIs(t, err, service.ErrGroupExists)
	require.Equal(t, 1, dupTestCount(t, client, `SELECT COUNT(*) FROM groups WHERE name=$1`, name))
	require.Equal(t, before, dupTestCount(t, client, `SELECT COUNT(*) FROM scheduler_outbox WHERE group_id=$1`, src.ID))
}

func TestCreateFromSourceRollsBackOnOutboxFailure(t *testing.T) {
	client, db := isolatedSuiteDB(t)
	ctx := context.Background()
	src := dupTestSourceGroup(t, client, fmt.Sprintf("dup-outbox-src-%s", t.Name()))
	acc := dupTestAccount(t, client, "ob1", service.AccountTypeAPIKey, false)
	dupTestBind(t, client, acc, src.ID, 10)

	// Force the scheduler outbox insert to fail for this test only.
	_, err := client.ExecContext(ctx, `
CREATE OR REPLACE FUNCTION test_fail_outbox() RETURNS trigger AS $$
BEGIN RAISE EXCEPTION 'forced outbox failure'; END; $$ LANGUAGE plpgsql`)
	require.NoError(t, err)
	_, err = client.ExecContext(ctx, `CREATE TRIGGER test_fail_outbox_trg BEFORE INSERT ON scheduler_outbox
FOR EACH ROW EXECUTE FUNCTION test_fail_outbox()`)
	require.NoError(t, err)
	defer func() {
		_, _ = client.ExecContext(ctx, `DROP TRIGGER IF EXISTS test_fail_outbox_trg ON scheduler_outbox`)
		_, _ = client.ExecContext(ctx, `DROP FUNCTION IF EXISTS test_fail_outbox()`)
	}()

	name := fmt.Sprintf("dup-outbox-copy-%s", t.Name())
	repo := NewGroupRepository(client, db).(*groupRepository)
	err = repo.CreateFromSource(ctx, dupTestCopy(name, false), src.ID)
	require.Error(t, err)
	require.Equal(t, 0, dupTestCount(t, client, `SELECT COUNT(*) FROM groups WHERE name=$1`, name), "group insert must roll back")
	require.Equal(t, 0, dupTestCount(t, client,
		`SELECT COUNT(*) FROM account_groups ag JOIN groups g ON g.id=ag.group_id WHERE g.name=$1`, name), "bindings must roll back")
}

func TestCreateFromSourceReplayReturnsSingleCopyAndSingleOutboxEvent(t *testing.T) {
	client, db := isolatedSuiteDB(t)
	ctx := context.Background()
	src := dupTestSourceGroup(t, client, fmt.Sprintf("dup-replay-src-%s", t.Name()))
	repo := NewGroupRepository(client, db).(*groupRepository)

	opID := fmt.Sprintf("%x", sha256.Sum256([]byte(t.Name())))
	first := dupTestCopy(fmt.Sprintf("dup-replay-copy-%s", t.Name()), false)
	first.DuplicateOperationID = opID
	require.NoError(t, repo.CreateFromSource(ctx, first, src.ID))

	found, err := repo.FindByDuplicateOperationID(ctx, opID)
	require.NoError(t, err)
	require.NotNil(t, found)
	require.Equal(t, first.ID, found.ID)

	second := dupTestCopy(fmt.Sprintf("dup-replay-other-%s", t.Name()), false)
	second.DuplicateOperationID = opID
	require.Error(t, repo.CreateFromSource(ctx, second, src.ID), "same operation id must not create a second copy")
	require.Equal(t, 1, dupTestCount(t, client,
		`SELECT COUNT(*) FROM groups WHERE duplicate_operation_id=$1`, opID))
	require.Equal(t, 1, dupTestCount(t, client,
		`SELECT COUNT(*) FROM scheduler_outbox WHERE event_type=$1 AND group_id=$2`,
		service.SchedulerOutboxEventGroupChanged, first.ID))
}

func TestDuplicateVideoPricesAreIndependentOfSource(t *testing.T) {
	client, db := isolatedSuiteDB(t)
	ctx := context.Background()
	src := dupTestSourceGroup(t, client, fmt.Sprintf("dup-video-src-%s", t.Name()))
	repo := NewGroupRepository(client, db).(*groupRepository)

	copyG := dupTestCopy(fmt.Sprintf("dup-video-copy-%s", t.Name()), false)
	require.NoError(t, repo.CreateFromSource(ctx, copyG, src.ID))

	_, err := client.Group.UpdateOneID(src.ID).
		SetVideoModelPrices(map[string]map[string]float64{"grok": {"480p": 9.9}}).
		Save(ctx)
	require.NoError(t, err)

	stored, err := repo.GetByID(ctx, copyG.ID)
	require.NoError(t, err)
	require.Equal(t, 0.1, stored.VideoModelPrices["grok"]["480p"], "copy must keep its own price after source edit")

	stored.VideoModelPrices["grok"]["480p"] = 0.8
	require.NoError(t, repo.Update(ctx, stored))
	original, err := repo.GetByID(ctx, src.ID)
	require.NoError(t, err)
	require.Equal(t, 9.9, original.VideoModelPrices["grok"]["480p"], "source must keep its own price after copy edit")
}

func TestFindByDuplicateOperationIDIgnoresSoftDeletedCopy(t *testing.T) {
	client, db := isolatedSuiteDB(t)
	ctx := context.Background()
	src := dupTestSourceGroup(t, client, fmt.Sprintf("dup-softdel-src-%s", t.Name()))
	repo := NewGroupRepository(client, db).(*groupRepository)

	const opID = "op-softdel-0001"
	copyG := dupTestCopy(fmt.Sprintf("dup-softdel-copy-%s", t.Name()), false)
	copyG.DuplicateOperationID = opID
	require.NoError(t, repo.CreateFromSource(ctx, copyG, src.ID))

	found, err := repo.FindByDuplicateOperationID(ctx, opID)
	require.NoError(t, err)
	require.NotNil(t, found, "live copy must be found before soft delete")

	_, err = client.Group.UpdateOneID(copyG.ID).SetDeletedAt(time.Now()).Save(ctx)
	require.NoError(t, err)

	found, err = repo.FindByDuplicateOperationID(ctx, opID)
	require.NoError(t, err)
	require.Nil(t, found, "soft-deleted copy must not be returned for replay")
}
