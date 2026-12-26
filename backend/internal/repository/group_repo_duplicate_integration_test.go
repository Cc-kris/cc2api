//go:build integration

package repository

import (
	"context"
	"crypto/sha256"
	"fmt"
	"sync"
	"sync/atomic"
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

func TestCreateFromSourceCopiesCompositeRoutesAndNewFields(t *testing.T) {
	client, db := isolatedSuiteDB(t)
	ctx := context.Background()
	name := fmt.Sprintf("dup-composite-src-%s", t.Name())
	pricing := map[string]any{
		"gpt-5": map[string]any{
			"input": "0.15",
			"intervals": []map[string]any{
				{"min_tokens": 0, "max_tokens": 128, "input": "0.12", "output": "0.24"},
			},
		},
	}
	allowlist := map[string][]string{service.GroupModelAllowlistPatternsKey: {"gpt-4*", "gpt-5*"}}
	i18n := service.GroupI18n{
		"en": {"name": "EN name", "description": "EN desc"},
		"zh": {"name": "中文名称", "description": "中文描述"},
	}
	src, err := client.Group.Create().
		SetName(name).
		SetPlatform(service.PlatformComposite).
		SetStatus("active").
		SetRequireOauthOnly(true).
		SetFailoverOnAnyError(true).
		SetLongContextPricingEnabled(true).
		SetModelPricing(pricing).
		SetModelAllowlist(allowlist).
		SetI18n(i18n).
		SetProfitControlEnabled(true).
		SetProfitMinMargin(0.2).
		SetProfitSafetyBuffer(0.05).
		Save(ctx)
	require.NoError(t, err)

	for i := 0; i < 5; i++ {
		accountID := dupTestAccount(t, client, fmt.Sprintf("composite-oauth-%d", i), service.AccountTypeOAuth, false)
		dupTestBind(t, client, accountID, src.ID, 10+i)
	}
	deletedAccountID := dupTestAccount(t, client, "composite-deleted", service.AccountTypeOAuth, true)
	dupTestBind(t, client, deletedAccountID, src.ID, 99)

	insertRoute := func(groupID int64, publicModel, matchType, targetPlatform, upstreamModel, endpoint string, priority int, enabled bool, notes string, deleted bool) int64 {
		t.Helper()
		var id int64
		err := db.QueryRowContext(ctx, `INSERT INTO composite_model_routes
			(group_id, public_model, match_type, target_platform, upstream_model, endpoint, priority, enabled, notes, deleted_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,CASE WHEN $10 THEN NOW() END) RETURNING id`,
			groupID, publicModel, matchType, targetPlatform, upstreamModel, endpoint, priority, enabled, notes, deleted).Scan(&id)
		require.NoError(t, err)
		return id
	}
	firstRouteID := insertRoute(src.ID, "public-exact", "exact", "openai", "upstream-exact", "responses", 11, true, "exact notes", false)
	insertRoute(src.ID, "public-prefix", "prefix", "anthropic", "upstream-prefix", "messages", 22, false, "prefix notes", false)
	insertRoute(src.ID, "public-deleted", "exact", "gemini", "upstream-deleted", "any", 33, true, "deleted notes", true)
	otherGroup := dupTestSourceGroup(t, client, fmt.Sprintf("dup-composite-other-%s", t.Name()))
	insertRoute(otherGroup.ID, "public-other", "exact", "openai", "upstream-other", "any", 44, true, "other notes", false)

	type routeValue struct {
		publicModel, matchType, targetPlatform, upstreamModel, endpoint string
		priority                                                        int
		enabled                                                         bool
		notes                                                           string
	}
	readRoutes := func(groupID int64) []routeValue {
		t.Helper()
		rows, queryErr := client.QueryContext(ctx, `SELECT public_model, match_type, target_platform, upstream_model, endpoint, priority, enabled, notes
			FROM composite_model_routes WHERE group_id=$1 AND deleted_at IS NULL ORDER BY public_model`, groupID)
		require.NoError(t, queryErr)
		defer func() { _ = rows.Close() }()
		var routes []routeValue
		for rows.Next() {
			var route routeValue
			require.NoError(t, rows.Scan(&route.publicModel, &route.matchType, &route.targetPlatform, &route.upstreamModel,
				&route.endpoint, &route.priority, &route.enabled, &route.notes))
			routes = append(routes, route)
		}
		require.NoError(t, rows.Err())
		return routes
	}
	sourceRoutes := readRoutes(src.ID)
	require.Len(t, sourceRoutes, 2, "source must expose only its own live routes")

	repo := NewGroupRepository(client, db)
	copyGroup, err := service.NewGroupService(repo, nil).DuplicateGroup(ctx, src.ID, "admin:42", "composite-copy")
	require.NoError(t, err)
	require.NotEqual(t, src.ID, copyGroup.ID)
	stored, err := repo.GetByID(ctx, copyGroup.ID)
	require.NoError(t, err)
	require.Equal(t, "inactive", stored.Status)
	require.Equal(t, service.PlatformComposite, stored.Platform)
	require.True(t, stored.RequireOAuthOnly)
	require.True(t, stored.FailoverOnAnyError)
	require.True(t, stored.LongContextPricingEnabled)
	require.Equal(t, map[string]service.GroupModelPricing{
		"gpt-5": {Input: "0.15", Intervals: []service.GroupPricingInterval{{MinTokens: 0, MaxTokens: intPointer(128), Input: "0.12", Output: "0.24"}}},
	}, stored.ModelPricing)
	require.Equal(t, allowlist, stored.ModelAllowlist, "model allowlist must be written as configured")
	require.Equal(t, i18n, stored.I18n, "localized group fields must be written as configured")
	require.True(t, stored.ProfitControlEnabled, "profit control enabled must be copied as configured")
	require.Equal(t, 0.2, stored.ProfitMinMargin, "profit minimum margin must be copied as configured")
	require.Equal(t, 0.05, stored.ProfitSafetyBuffer, "profit safety buffer must be copied as configured")
	require.EqualValues(t, 5, stored.AccountCount, "deleted source account must not be copied")
	require.Len(t, readRoutes(copyGroup.ID), 2)
	require.Equal(t, sourceRoutes, readRoutes(copyGroup.ID), "all live routing fields must be retained")

	_, err = client.ExecContext(ctx, `UPDATE composite_model_routes SET public_model='source-edited', notes='source edited'
		WHERE id=$1 AND group_id=$2`, firstRouteID, src.ID)
	require.NoError(t, err)
	require.Equal(t, sourceRoutes, readRoutes(copyGroup.ID), "copy must be independent after source route edits")
	require.NotEqual(t, sourceRoutes, readRoutes(src.ID))
}

func intPointer(value int) *int { return &value }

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

// Hold the first insert until every caller has missed both the operation and
// name lookups. Conflict recovery then runs against the real committed row.
type duplicateInsertBarrierRepo struct {
	*groupRepository
	attempts atomic.Int32
	workers  int32
	ready    chan struct{}
}

func (r *duplicateInsertBarrierRepo) CreateFromSource(ctx context.Context, group *service.Group, sourceID int64) error {
	if r.attempts.Add(1) == r.workers {
		close(r.ready)
	}
	select {
	case <-r.ready:
		return r.groupRepository.CreateFromSource(ctx, group, sourceID)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestDuplicateGroupConcurrentSameKeyReturnsSingleCopyAndOutboxEvent(t *testing.T) {
	client, db := isolatedSuiteDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	source := dupTestSourceGroup(t, client, "dup-concurrent-source")
	groupsBefore := dupTestCount(t, client, `SELECT COUNT(*) FROM groups`)
	eventsBefore := dupTestCount(t, client, `SELECT COUNT(*) FROM scheduler_outbox`)

	const workers = 8
	const actorScope = "admin:42"
	const operationKey = "concurrent-same-key"
	repo := &duplicateInsertBarrierRepo{
		groupRepository: NewGroupRepository(client, db).(*groupRepository),
		workers:         workers,
		ready:           make(chan struct{}),
	}
	svc := service.NewGroupService(repo, nil)
	var results [workers]struct {
		group *service.Group
		err   error
	}
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() {
			results[i].group, results[i].err = svc.DuplicateGroup(ctx, source.ID, actorScope, operationKey)
		})
	}
	wg.Wait()

	for _, result := range results {
		require.NoError(t, result.err)
		require.NotNil(t, result.group)
		require.Equal(t, results[0].group.ID, result.group.ID, "same operation must converge to the same copy")
		require.Equal(t, results[0].group.DuplicateOperationID, result.group.DuplicateOperationID)
	}
	copyID, operationID := results[0].group.ID, results[0].group.DuplicateOperationID
	require.NotZero(t, copyID)
	require.NotEqual(t, source.ID, copyID)
	require.NotEmpty(t, operationID)
	require.EqualValues(t, workers, repo.attempts.Load())
	assertSingleCopy := func() {
		t.Helper()
		require.Equal(t, groupsBefore+1, dupTestCount(t, client, `SELECT COUNT(*) FROM groups`))
		require.Equal(t, 1, dupTestCount(t, client,
			`SELECT COUNT(*) FROM groups WHERE id=$1 AND duplicate_operation_id=$2 AND deleted_at IS NULL`, copyID, operationID))
		require.Equal(t, eventsBefore+1, dupTestCount(t, client, `SELECT COUNT(*) FROM scheduler_outbox`))
		require.Equal(t, 1, dupTestCount(t, client,
			`SELECT COUNT(*) FROM scheduler_outbox WHERE event_type=$1 AND group_id=$2`,
			service.SchedulerOutboxEventGroupChanged, copyID))
	}
	assertSingleCopy()

	replay, err := svc.DuplicateGroup(ctx, source.ID, actorScope, operationKey)
	require.NoError(t, err)
	require.Equal(t, copyID, replay.ID, "sequential replay must return the committed copy")
	require.EqualValues(t, workers, repo.attempts.Load(), "replay must not attempt a new insert")
	assertSingleCopy()

	otherScope, err := svc.DuplicateGroup(ctx, source.ID, "admin:43", operationKey)
	require.NoError(t, err)
	require.NotEqual(t, copyID, otherScope.ID, "different actor scope must create an independent copy")
	require.NotEqual(t, operationID, otherScope.DuplicateOperationID)
	require.Equal(t, 1, dupTestCount(t, client,
		`SELECT COUNT(*) FROM scheduler_outbox WHERE event_type=$1 AND group_id=$2`,
		service.SchedulerOutboxEventGroupChanged, otherScope.ID))
	require.Equal(t, groupsBefore+2, dupTestCount(t, client, `SELECT COUNT(*) FROM groups`))
	require.Equal(t, eventsBefore+2, dupTestCount(t, client, `SELECT COUNT(*) FROM scheduler_outbox`))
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
