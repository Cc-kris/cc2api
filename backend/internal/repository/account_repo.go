// Package repository 实现数据访问层（Repository Pattern）。
//
// 该包提供了与数据库交互的所有操作，包括 CRUD、复杂查询和批量操作。
// 采用 Repository 模式将数据访问逻辑与业务逻辑分离，便于测试和维护。
//
// 主要特性：
//   - 使用 Ent ORM 进行类型安全的数据库操作
//   - 对于复杂查询（如批量更新、聚合统计）使用原生 SQL
//   - 提供统一的错误翻译机制，将数据库错误转换为业务错误
//   - 支持软删除，所有查询自动过滤已删除记录
package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	dbaccount "github.com/Wei-Shaw/sub2api/ent/account"
	dbaccountfinanceprofile "github.com/Wei-Shaw/sub2api/ent/accountfinanceprofile"
	dbaccountgroup "github.com/Wei-Shaw/sub2api/ent/accountgroup"
	dbaccountupstreammultiplierchange "github.com/Wei-Shaw/sub2api/ent/accountupstreammultiplierchange"
	dbgroup "github.com/Wei-Shaw/sub2api/ent/group"
	dbpredicate "github.com/Wei-Shaw/sub2api/ent/predicate"
	dbproxy "github.com/Wei-Shaw/sub2api/ent/proxy"
	dbuser "github.com/Wei-Shaw/sub2api/ent/user"
	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
	"github.com/shopspring/decimal"

	entsql "entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/sqljson"
)

// accountRepository 实现 service.AccountRepository 接口。
// 提供 AI API 账户的完整数据访问功能。
//
// 设计说明：
//   - client: Ent 客户端，用于类型安全的 ORM 操作
//   - sql: 原生 SQL 执行器，用于复杂查询和批量操作
//   - schedulerCache: 调度器缓存，用于在账号状态变更时同步快照
type accountRepository struct {
	client *dbent.Client // Ent ORM 客户端
	sql    sqlExecutor   // 原生 SQL 执行接口
	db     *sql.DB       // 生产事务入口；测试替身可仅提供 sqlExecutor
	// schedulerCache 用于在账号状态变更时主动同步快照到缓存，
	// 确保粘性会话能及时感知账号不可用状态。
	// Used to proactively sync account snapshot to cache when status changes,
	// ensuring sticky sessions can promptly detect unavailable accounts.
	schedulerCache service.SchedulerCache
	// snapshotSyncLocks 按 accountID 串行化 DB 回读 -> 缓存写入，
	// 防止并发模型冷却时较早提交的读取覆盖较晚提交的完整快照。
	// 使用指针以兼容 accountTransactionScope 的值拷贝。
	snapshotSyncLocks *sync.Map
}

// These prefixes are reserved for observed Codex quota data, not editable account settings.
var codexQuotaExtraPrefixes = [...]string{
	"codex_primary_",
	"codex_secondary_",
	"codex_5h_",
	"codex_7d_",
	"codex_reset_credit_",
}

const codexQuotaUpdatedAtKey = "codex_usage_updated_at"

var schedulerNeutralExtraKeys = map[string]struct{}{
	"codex_credits_snapshot":     {},
	"codex_referral_snapshot":    {},
	"grok_billing_snapshot":      {},
	"session_window_utilization": {},
}

const postgresParameterBatchSize = 50000

// NewAccountRepository 创建账户仓储实例。
// 这是对外暴露的构造函数，返回接口类型以便于依赖注入。
func NewAccountRepository(client *dbent.Client, sqlDB *sql.DB, schedulerCache service.SchedulerCache) service.AccountRepository {
	return newAccountRepositoryWithSQL(client, sqlDB, schedulerCache)
}

// newAccountRepositoryWithSQL 是内部构造函数，支持依赖注入 SQL 执行器。
// 这种设计便于单元测试时注入 mock 对象。
func newAccountRepositoryWithSQL(client *dbent.Client, sqlq sqlExecutor, schedulerCache service.SchedulerCache) *accountRepository {
	db, _ := sqlq.(*sql.DB)
	return &accountRepository{
		client:            client,
		sql:               sqlq,
		db:                db,
		schedulerCache:    schedulerCache,
		snapshotSyncLocks: &sync.Map{},
	}
}

func (r *accountRepository) Create(ctx context.Context, account *service.Account) error {
	if scoped := r.accountTransactionScope(ctx); scoped != r {
		return scoped.Create(ctx, account)
	}
	if account == nil {
		return service.ErrAccountNilInput
	}

	builder := r.client.Account.Create().
		SetName(account.Name).
		SetNillableNotes(account.Notes).
		SetPlatform(account.Platform).
		SetType(account.Type).
		SetCredentials(normalizeJSONMap(service.SanitizeStoredCredentials(account.Credentials))).
		SetExtra(normalizeJSONMap(stripOpenCodeGoManagedExtra(mergeManagedCatalogExtra(account.Extra, nil)))).
		SetConcurrency(account.Concurrency).
		SetPriority(account.Priority).
		SetStatus(account.Status).
		SetErrorMessage(account.ErrorMessage).
		SetSchedulable(account.Schedulable).
		SetAutoPauseOnExpired(account.AutoPauseOnExpired)

	if account.RateMultiplier != nil {
		builder.SetRateMultiplier(*account.RateMultiplier)
	}
	builder.SetNillableUpstreamCostMultiplier(account.UpstreamCostMultiplier)
	builder.SetNillableUpstreamCostMultiplierUpdatedAt(account.UpstreamCostMultiplierUpdatedAt)
	if account.LoadFactor != nil {
		builder.SetLoadFactor(*account.LoadFactor)
	}

	if account.ProxyID != nil {
		builder.SetProxyID(*account.ProxyID)
	}
	if account.LastUsedAt != nil {
		builder.SetLastUsedAt(*account.LastUsedAt)
	}
	if account.ExpiresAt != nil {
		builder.SetExpiresAt(*account.ExpiresAt)
	}
	if account.RateLimitedAt != nil {
		builder.SetRateLimitedAt(*account.RateLimitedAt)
	}
	if account.RateLimitResetAt != nil {
		builder.SetRateLimitResetAt(*account.RateLimitResetAt)
	}
	if account.OverloadUntil != nil {
		builder.SetOverloadUntil(*account.OverloadUntil)
	}
	if account.SessionWindowStart != nil {
		builder.SetSessionWindowStart(*account.SessionWindowStart)
	}
	if account.SessionWindowEnd != nil {
		builder.SetSessionWindowEnd(*account.SessionWindowEnd)
	}
	if account.SessionWindowStatus != "" {
		builder.SetSessionWindowStatus(account.SessionWindowStatus)
	}

	builder.SetQuotaDimension(dbaccount.QuotaDimension(account.QuotaDimensionOrDefault()))
	if account.ParentAccountID != nil {
		builder.SetParentAccountID(*account.ParentAccountID)
	}

	created, err := builder.Save(ctx)
	if err != nil {
		return translatePersistenceError(err, service.ErrAccountNotFound, nil)
	}

	account.ID = created.ID
	account.CreatedAt = created.CreatedAt
	account.UpdatedAt = created.UpdatedAt
	if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountChanged, &account.ID, nil, buildSchedulerGroupPayload(account.GroupIDs)); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue account create failed: account=%d err=%v", account.ID, err)
	}
	return nil
}

func (r *accountRepository) CreateWithUpstreamMultiplierAudit(ctx context.Context, account *service.Account, operatorID *int64, reason string) error {
	if account == nil {
		return service.ErrAccountNilInput
	}
	if account.UpstreamCostMultiplier == nil || account.UpstreamCostMultiplierUpdatedAt == nil {
		return errors.New("upstream cost multiplier and effective time are required")
	}
	tx, err := r.client.Tx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	builder := tx.Account.Create().
		SetName(account.Name).
		SetNillableNotes(account.Notes).
		SetPlatform(account.Platform).
		SetType(account.Type).
		SetCredentials(normalizeJSONMap(service.SanitizeStoredCredentials(account.Credentials))).
		SetExtra(normalizeJSONMap(stripOpenCodeGoManagedExtra(mergeManagedCatalogExtra(account.Extra, nil)))).
		SetConcurrency(account.Concurrency).
		SetPriority(account.Priority).
		SetStatus(account.Status).
		SetErrorMessage(account.ErrorMessage).
		SetSchedulable(account.Schedulable).
		SetAutoPauseOnExpired(account.AutoPauseOnExpired).
		SetUpstreamCostMultiplier(*account.UpstreamCostMultiplier).
		SetUpstreamCostMultiplierUpdatedAt(*account.UpstreamCostMultiplierUpdatedAt)
	if account.RateMultiplier != nil {
		builder.SetRateMultiplier(*account.RateMultiplier)
	}
	if account.LoadFactor != nil {
		builder.SetLoadFactor(*account.LoadFactor)
	}
	if account.ProxyID != nil {
		builder.SetProxyID(*account.ProxyID)
	}
	if account.LastUsedAt != nil {
		builder.SetLastUsedAt(*account.LastUsedAt)
	}
	if account.ExpiresAt != nil {
		builder.SetExpiresAt(*account.ExpiresAt)
	}
	if account.RateLimitedAt != nil {
		builder.SetRateLimitedAt(*account.RateLimitedAt)
	}
	if account.RateLimitResetAt != nil {
		builder.SetRateLimitResetAt(*account.RateLimitResetAt)
	}
	if account.OverloadUntil != nil {
		builder.SetOverloadUntil(*account.OverloadUntil)
	}
	if account.SessionWindowStart != nil {
		builder.SetSessionWindowStart(*account.SessionWindowStart)
	}
	if account.SessionWindowEnd != nil {
		builder.SetSessionWindowEnd(*account.SessionWindowEnd)
	}
	if account.SessionWindowStatus != "" {
		builder.SetSessionWindowStatus(account.SessionWindowStatus)
	}

	created, err := builder.Save(ctx)
	if err != nil {
		return translatePersistenceError(err, service.ErrAccountNotFound, nil)
	}
	audit := tx.AccountUpstreamMultiplierChange.Create().
		SetAccountID(created.ID).
		SetNewMultiplier(*account.UpstreamCostMultiplier).
		SetChangeType("created").
		SetEffectiveAt(*account.UpstreamCostMultiplierUpdatedAt).
		SetReason(reason)
	if operatorID != nil {
		audit.SetOperatorID(*operatorID)
	}
	auditCreated, err := audit.Save(ctx)
	if err != nil {
		return err
	}
	profile := tx.AccountFinanceProfile.Create().
		SetAccountID(created.ID).
		SetCostMode(service.FinanceCostModeContractMultiplier).
		SetEndpointSource("account_base_url").
		SetEndpointBaseURLSnapshot("").
		SetCredentialSource("account_api_key").
		SetCounterScope(service.FinanceCounterScopeAccount).
		SetBalanceUnitSemantics(service.FinanceUnitNone).
		SetAccountMultiplierChangeID(auditCreated.ID).
		SetAccountMultiplierSnapshot(*account.UpstreamCostMultiplier).
		SetContractType("multiplier").
		SetContractMultiplier(*account.UpstreamCostMultiplier).
		SetContractMultiplierChangeID(auditCreated.ID).
		SetReadinessStatus(service.AccountFinanceReadinessReadyContract).
		SetReadinessDetail(map[string]any{"issues": []string{}, "actions": []string{}}).
		SetVersion(1).
		SetEffectiveFrom(*account.UpstreamCostMultiplierUpdatedAt).
		SetReason("创建账号时初始化财务配置")
	if operatorID != nil {
		profile.SetCreatedBy(*operatorID)
	}
	profileCreated, err := profile.Save(ctx)
	if err != nil {
		return err
	}
	if _, err = tx.Account.UpdateOneID(created.ID).
		SetUpstreamCostMultiplierChangeID(auditCreated.ID).
		SetUpstreamCostMultiplierSource("account_config").
		SetCurrentFinanceProfileID(profileCreated.ID).
		Save(ctx); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}

	account.ID = created.ID
	account.UpstreamCostMultiplierChangeID = &auditCreated.ID
	account.UpstreamCostMultiplierSource = "account_config"
	account.CurrentFinanceProfileID = &profileCreated.ID
	account.CreatedAt = created.CreatedAt
	account.UpdatedAt = created.UpdatedAt
	if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountChanged, &account.ID, nil, buildSchedulerGroupPayload(account.GroupIDs)); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue audited account create failed: account=%d err=%v", account.ID, err)
	}
	return nil
}

func (r *accountRepository) UpdateUpstreamMultiplierWithAudit(
	ctx context.Context,
	accountID int64,
	expectedOld *decimal.Decimal,
	newMultiplier decimal.Decimal,
	effectiveAt time.Time,
	operatorID *int64,
	reason string,
) error {
	_, err := r.updateUpstreamMultiplierWithAudit(ctx, accountID, expectedOld, newMultiplier, effectiveAt, operatorID, reason, "account_config")
	return err
}

func (r *accountRepository) UpdateObservedUpstreamMultiplierWithAudit(
	ctx context.Context,
	accountID int64,
	expectedOld *decimal.Decimal,
	newMultiplier decimal.Decimal,
	effectiveAt time.Time,
	reason string,
) (int64, error) {
	changeID, err := r.updateUpstreamMultiplierWithAudit(
		ctx,
		accountID,
		expectedOld,
		newMultiplier,
		effectiveAt,
		nil,
		reason,
		service.AccountFinanceMultiplierSourceUpstreamUsage,
	)
	if err != nil {
		return 0, err
	}
	if err = enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountChanged, &accountID, nil, nil); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue observed multiplier update failed: account=%d err=%v", accountID, err)
	}
	r.syncSchedulerAccountSnapshot(ctx, accountID)
	return changeID, nil
}

func (r *accountRepository) updateUpstreamMultiplierWithAudit(
	ctx context.Context,
	accountID int64,
	expectedOld *decimal.Decimal,
	newMultiplier decimal.Decimal,
	effectiveAt time.Time,
	operatorID *int64,
	reason string,
	source string,
) (int64, error) {
	tx, err := r.client.Tx(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()

	current, err := tx.Account.Query().
		Where(dbaccount.IDEQ(accountID)).
		ForUpdate().
		Only(ctx)
	if err != nil {
		return 0, translatePersistenceError(err, service.ErrAccountNotFound, nil)
	}
	if !decimalPointersEqual(current.UpstreamCostMultiplier, expectedOld) {
		return 0, service.ErrAccountUpstreamMultiplierConflict
	}
	if _, err = tx.Account.UpdateOneID(accountID).
		SetUpstreamCostMultiplier(newMultiplier).
		SetUpstreamCostMultiplierUpdatedAt(effectiveAt).
		Save(ctx); err != nil {
		return 0, err
	}
	audit := tx.AccountUpstreamMultiplierChange.Create().
		SetAccountID(accountID).
		SetNillableOldMultiplier(expectedOld).
		SetNewMultiplier(newMultiplier).
		SetChangeType("updated").
		SetEffectiveAt(effectiveAt).
		SetReason(reason)
	if operatorID != nil {
		audit.SetOperatorID(*operatorID)
	}
	auditCreated, err := audit.Save(ctx)
	if err != nil {
		return 0, err
	}
	profileID, err := rolloverAccountFinanceProfileForMultiplierChange(ctx, tx, current, auditCreated.ID, newMultiplier, effectiveAt, operatorID, reason)
	if err != nil {
		return 0, err
	}
	if _, err = tx.Account.UpdateOneID(accountID).
		SetUpstreamCostMultiplierChangeID(auditCreated.ID).
		SetUpstreamCostMultiplierSource(source).
		SetCurrentFinanceProfileID(profileID).
		Save(ctx); err != nil {
		return 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return auditCreated.ID, nil
}

func (r *accountRepository) UpdateAccountWithUpstreamMultiplierAudit(
	ctx context.Context,
	account *service.Account,
	expectedOld *decimal.Decimal,
	newMultiplier decimal.Decimal,
	effectiveAt time.Time,
	operatorID *int64,
	reason string,
) error {
	if account == nil {
		return service.ErrAccountNilInput
	}
	tx, err := r.client.Tx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	current, err := tx.Account.Query().
		Where(dbaccount.IDEQ(account.ID)).
		ForUpdate().
		Only(ctx)
	if err != nil {
		return translatePersistenceError(err, service.ErrAccountNotFound, nil)
	}
	if !decimalPointersEqual(current.UpstreamCostMultiplier, expectedOld) {
		return service.ErrAccountUpstreamMultiplierConflict
	}

	schedulable := account.Schedulable
	if account.Status == service.StatusError {
		schedulable = false
	}
	builder := tx.Account.UpdateOneID(account.ID).
		SetName(account.Name).
		SetNillableNotes(account.Notes).
		SetPlatform(account.Platform).
		SetType(account.Type).
		SetCredentials(normalizeJSONMap(service.SanitizeStoredCredentials(account.Credentials))).
		SetExtra(normalizeJSONMap(mergeOpenCodeGoManagedExtraForUpdate(account, current, mergeAccountExtraForUpdate(account.Extra, current.Extra)))).
		SetConcurrency(account.Concurrency).
		SetPriority(account.Priority).
		SetStatus(account.Status).
		SetErrorMessage(account.ErrorMessage).
		SetSchedulable(schedulable).
		SetAutoPauseOnExpired(account.AutoPauseOnExpired).
		SetUpstreamCostMultiplier(newMultiplier).
		SetUpstreamCostMultiplierUpdatedAt(effectiveAt)
	if account.RateMultiplier != nil {
		builder.SetRateMultiplier(*account.RateMultiplier)
	}
	if account.LoadFactor != nil {
		builder.SetLoadFactor(*account.LoadFactor)
	} else {
		builder.ClearLoadFactor()
	}
	if account.ProxyID != nil {
		builder.SetProxyID(*account.ProxyID)
	} else {
		builder.ClearProxyID()
	}
	if account.LastUsedAt != nil {
		builder.SetLastUsedAt(*account.LastUsedAt)
	} else {
		builder.ClearLastUsedAt()
	}
	if account.ExpiresAt != nil {
		builder.SetExpiresAt(*account.ExpiresAt)
	} else {
		builder.ClearExpiresAt()
	}
	if account.RateLimitedAt != nil {
		builder.SetRateLimitedAt(*account.RateLimitedAt)
	} else {
		builder.ClearRateLimitedAt()
	}
	if account.RateLimitResetAt != nil {
		builder.SetRateLimitResetAt(*account.RateLimitResetAt)
	} else {
		builder.ClearRateLimitResetAt()
	}
	if account.OverloadUntil != nil {
		builder.SetOverloadUntil(*account.OverloadUntil)
	} else {
		builder.ClearOverloadUntil()
	}
	if account.SessionWindowStart != nil {
		builder.SetSessionWindowStart(*account.SessionWindowStart)
	} else {
		builder.ClearSessionWindowStart()
	}
	if account.SessionWindowEnd != nil {
		builder.SetSessionWindowEnd(*account.SessionWindowEnd)
	} else {
		builder.ClearSessionWindowEnd()
	}
	if account.SessionWindowStatus != "" {
		builder.SetSessionWindowStatus(account.SessionWindowStatus)
	} else {
		builder.ClearSessionWindowStatus()
	}
	if account.Notes == nil {
		builder.ClearNotes()
	}
	updated, err := builder.Save(ctx)
	if err != nil {
		return translatePersistenceError(err, service.ErrAccountNotFound, nil)
	}
	audit := tx.AccountUpstreamMultiplierChange.Create().
		SetAccountID(account.ID).
		SetNillableOldMultiplier(expectedOld).
		SetNewMultiplier(newMultiplier).
		SetChangeType("updated").
		SetEffectiveAt(effectiveAt).
		SetReason(reason)
	if operatorID != nil {
		audit.SetOperatorID(*operatorID)
	}
	auditCreated, err := audit.Save(ctx)
	if err != nil {
		return err
	}
	profileID, err := rolloverAccountFinanceProfileForMultiplierChange(ctx, tx, current, auditCreated.ID, newMultiplier, effectiveAt, operatorID, reason)
	if err != nil {
		return err
	}
	if _, err = tx.Account.UpdateOneID(account.ID).
		SetUpstreamCostMultiplierChangeID(auditCreated.ID).
		SetUpstreamCostMultiplierSource("account_config").
		SetCurrentFinanceProfileID(profileID).
		Save(ctx); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	account.UpstreamCostMultiplier = &newMultiplier
	account.UpstreamCostMultiplierUpdatedAt = &effectiveAt
	account.UpstreamCostMultiplierChangeID = &auditCreated.ID
	account.UpstreamCostMultiplierSource = "account_config"
	account.CurrentFinanceProfileID = &profileID
	account.UpdatedAt = updated.UpdatedAt
	account.Extra = updated.Extra
	if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountChanged, &account.ID, nil, buildSchedulerGroupPayload(account.GroupIDs)); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue audited account update failed: account=%d err=%v", account.ID, err)
	}
	r.syncSchedulerAccountSnapshot(ctx, account.ID)
	return nil
}

func decimalPointersEqual(left, right *decimal.Decimal) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return left.Equal(*right)
}

func rolloverAccountFinanceProfileForMultiplierChange(
	ctx context.Context,
	tx *dbent.Tx,
	account *dbent.Account,
	multiplierChangeID int64,
	newMultiplier decimal.Decimal,
	effectiveAt time.Time,
	operatorID *int64,
	reason string,
) (int64, error) {
	if tx == nil || account == nil {
		return 0, service.ErrAccountNilInput
	}
	current, err := tx.AccountFinanceProfile.Query().
		Where(
			dbaccountfinanceprofile.AccountIDEQ(account.ID),
			dbaccountfinanceprofile.EffectiveToIsNil(),
		).
		ForUpdate().
		Only(ctx)
	if dbent.IsNotFound(err) {
		builder := tx.AccountFinanceProfile.Create().
			SetAccountID(account.ID).
			SetCostMode(service.FinanceCostModeContractMultiplier).
			SetEndpointSource("account_base_url").
			SetEndpointBaseURLSnapshot("").
			SetCredentialSource("account_api_key").
			SetCounterScope(service.FinanceCounterScopeAccount).
			SetBalanceUnitSemantics(service.FinanceUnitNone).
			SetAccountMultiplierChangeID(multiplierChangeID).
			SetAccountMultiplierSnapshot(newMultiplier).
			SetContractType("multiplier").
			SetContractMultiplier(newMultiplier).
			SetContractMultiplierChangeID(multiplierChangeID).
			SetReadinessStatus(service.AccountFinanceReadinessReadyContract).
			SetReadinessDetail(map[string]any{"issues": []string{}, "actions": []string{}}).
			SetVersion(1).
			SetEffectiveFrom(effectiveAt).
			SetReason("账号倍率变更时初始化财务配置：" + strings.TrimSpace(reason)).
			SetNillableCreatedBy(operatorID)
		created, createErr := builder.Save(ctx)
		if createErr != nil {
			return 0, createErr
		}
		return created.ID, nil
	}
	if err != nil {
		return 0, err
	}
	if !effectiveAt.After(current.EffectiveFrom) {
		return 0, service.ErrAccountFinanceProfileConflict
	}
	if _, err = tx.AccountFinanceProfile.UpdateOneID(current.ID).
		SetEffectiveTo(effectiveAt).
		Save(ctx); err != nil {
		return 0, err
	}

	contractMultiplier := current.ContractMultiplier
	contractMultiplierChangeID := current.ContractMultiplierChangeID
	usesAccountMultiplierContract := current.ContractType != nil && strings.TrimSpace(*current.ContractType) == "multiplier" &&
		current.ContractMultiplier != nil && account.UpstreamCostMultiplier != nil && current.ContractMultiplier.Equal(*account.UpstreamCostMultiplier) &&
		current.ContractMultiplierChangeID != nil && account.UpstreamCostMultiplierChangeID != nil &&
		*current.ContractMultiplierChangeID == *account.UpstreamCostMultiplierChangeID
	if usesAccountMultiplierContract {
		contractMultiplier = &newMultiplier
		contractMultiplierChangeID = &multiplierChangeID
	}

	created, err := tx.AccountFinanceProfile.Create().
		SetAccountID(account.ID).
		SetNillableWalletID(current.WalletID).
		SetNillableProtocolVersionID(current.ProtocolVersionID).
		SetCostMode(current.CostMode).
		SetNillablePricingGroup(current.PricingGroup).
		SetEndpointSource(current.EndpointSource).
		SetEndpointBaseURLSnapshot(current.EndpointBaseURLSnapshot).
		SetCredentialSource(current.CredentialSource).
		SetCounterScope(current.CounterScope).
		SetNillableCounterScopeKey(current.CounterScopeKey).
		SetBalanceUnitSemantics(current.BalanceUnitSemantics).
		SetNillableRechargeOwnerType(current.RechargeOwnerType).
		SetNillableRechargeOwnerID(current.RechargeOwnerID).
		SetAccountMultiplierChangeID(multiplierChangeID).
		SetAccountMultiplierSnapshot(newMultiplier).
		SetNillableRawUpstreamMultiplier(current.RawUpstreamMultiplier).
		SetNillableContractType(current.ContractType).
		SetNillableContractMultiplier(contractMultiplier).
		SetNillableContractMultiplierChangeID(contractMultiplierChangeID).
		SetReadinessStatus(current.ReadinessStatus).
		SetReadinessDetail(current.ReadinessDetail).
		SetVersion(current.Version + 1).
		SetEffectiveFrom(effectiveAt).
		SetNillableCreatedBy(operatorID).
		SetReason("账号倍率变更同步财务配置：" + strings.TrimSpace(reason)).
		Save(ctx)
	if err != nil {
		return 0, err
	}
	return created.ID, nil
}

func (r *accountRepository) ListUpstreamMultiplierChanges(ctx context.Context, accountID int64, params pagination.PaginationParams) ([]service.AccountUpstreamMultiplierChange, *pagination.PaginationResult, error) {
	query := r.client.AccountUpstreamMultiplierChange.Query().
		Where(dbaccountupstreammultiplierchange.AccountIDEQ(accountID))
	total, err := query.Count(ctx)
	if err != nil {
		return nil, nil, err
	}
	rows, err := query.Clone().
		Order(dbent.Desc(dbaccountupstreammultiplierchange.FieldEffectiveAt), dbent.Desc(dbaccountupstreammultiplierchange.FieldID)).
		Offset(params.Offset()).
		Limit(params.Limit()).
		All(ctx)
	if err != nil {
		return nil, nil, err
	}
	operatorIDs := make([]int64, 0, len(rows))
	seenOperators := make(map[int64]struct{})
	for _, row := range rows {
		if row.OperatorID != nil {
			if _, ok := seenOperators[*row.OperatorID]; !ok {
				seenOperators[*row.OperatorID] = struct{}{}
				operatorIDs = append(operatorIDs, *row.OperatorID)
			}
		}
	}
	operatorNames := make(map[int64]string, len(operatorIDs))
	if len(operatorIDs) > 0 {
		users, userErr := r.client.User.Query().Where(dbuser.IDIn(operatorIDs...)).All(ctx)
		if userErr != nil {
			return nil, nil, userErr
		}
		for _, user := range users {
			operatorNames[user.ID] = user.Username
		}
	}
	items := make([]service.AccountUpstreamMultiplierChange, 0, len(rows))
	for _, row := range rows {
		var operatorName *string
		if row.OperatorID != nil {
			if name, ok := operatorNames[*row.OperatorID]; ok {
				value := name
				operatorName = &value
			}
		}
		items = append(items, service.AccountUpstreamMultiplierChange{
			ID: row.ID, AccountID: row.AccountID, OldMultiplier: row.OldMultiplier,
			NewMultiplier: row.NewMultiplier, ChangeType: row.ChangeType,
			EffectiveAt: row.EffectiveAt, OperatorID: row.OperatorID,
			OperatorName: operatorName, Reason: row.Reason, CreatedAt: row.CreatedAt,
		})
	}
	return items, paginationResultFromTotal(int64(total), params), nil
}

func (r *accountRepository) GetByID(ctx context.Context, id int64) (*service.Account, error) {
	if scoped := r.accountTransactionScope(ctx); scoped != r {
		return scoped.GetByID(ctx, id)
	}
	m, err := r.client.Account.Query().Where(dbaccount.IDEQ(id)).Only(ctx)
	if err != nil {
		return nil, translatePersistenceError(err, service.ErrAccountNotFound, nil)
	}

	accounts, err := r.accountsToService(ctx, []*dbent.Account{m})
	if err != nil {
		return nil, err
	}
	if len(accounts) == 0 {
		return nil, service.ErrAccountNotFound
	}
	return &accounts[0], nil
}

func (r *accountRepository) GetFinanceProfileByID(ctx context.Context, id int64) (*service.AccountFinanceProfile, error) {
	rows, err := r.sql.QueryContext(ctx, `SELECT `+accountFinanceProfileColumns+` FROM account_finance_profiles WHERE id=$1`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if err = rows.Err(); err != nil {
			return nil, err
		}
		return nil, service.ErrAccountFinanceProfileNotFound
	}
	profile, err := scanAccountFinanceProfile(rows)
	return profile, err
}

func (r *accountRepository) GetByIDs(ctx context.Context, ids []int64) ([]*service.Account, error) {
	uniqueIDs := uniquePositiveInt64s(ids)
	if len(uniqueIDs) == 0 {
		return []*service.Account{}, nil
	}

	client := clientFromContext(ctx, r.client)
	entAccounts := make([]*dbent.Account, 0, len(uniqueIDs))
	for start := 0; start < len(uniqueIDs); start += postgresParameterBatchSize {
		end := start + postgresParameterBatchSize
		if end > len(uniqueIDs) {
			end = len(uniqueIDs)
		}
		batch, err := client.Account.
			Query().
			Where(dbaccount.IDIn(uniqueIDs[start:end]...)).
			WithProxy().
			All(ctx)
		if err != nil {
			return nil, err
		}
		entAccounts = append(entAccounts, batch...)
	}
	if len(entAccounts) == 0 {
		return []*service.Account{}, nil
	}

	accountIDs := make([]int64, 0, len(entAccounts))
	entByID := make(map[int64]*dbent.Account, len(entAccounts))
	for _, acc := range entAccounts {
		entByID[acc.ID] = acc
		accountIDs = append(accountIDs, acc.ID)
	}

	groupsByAccount, groupIDsByAccount, accountGroupsByAccount, err := r.loadAccountGroups(ctx, accountIDs)
	if err != nil {
		return nil, err
	}
	financeAccountIDs := make([]int64, 0, len(entAccounts))
	for _, acc := range entAccounts {
		if acc.CurrentFinanceProfileID != nil {
			financeAccountIDs = append(financeAccountIDs, acc.ID)
		}
	}
	financeRuntimeByAccount, err := r.loadAccountFinanceRuntime(ctx, financeAccountIDs)
	if err != nil {
		return nil, err
	}

	outByID := make(map[int64]*service.Account, len(entAccounts))
	for _, entAcc := range entAccounts {
		out := accountEntityToService(entAcc)
		if out == nil {
			continue
		}

		// Prefer the preloaded proxy edge when available.
		if entAcc.Edges.Proxy != nil {
			out.Proxy = proxyEntityToService(entAcc.Edges.Proxy)
		}

		if groups, ok := groupsByAccount[entAcc.ID]; ok {
			out.Groups = groups
		}
		if groupIDs, ok := groupIDsByAccount[entAcc.ID]; ok {
			out.GroupIDs = groupIDs
		}
		if ags, ok := accountGroupsByAccount[entAcc.ID]; ok {
			out.AccountGroups = ags
		}
		if runtime, ok := financeRuntimeByAccount[entAcc.ID]; ok {
			out.FinanceCostMode = runtime.CostMode
			out.FinanceProtocolVersionID = cloneRepositoryInt64(runtime.ProtocolVersionID)
			out.FinanceProtocolConfig = runtime.ProtocolConfig
		}
		outByID[entAcc.ID] = out
	}

	// Preserve input order (first occurrence), and ignore missing IDs.
	out := make([]*service.Account, 0, len(uniqueIDs))
	for _, id := range uniqueIDs {
		if _, ok := entByID[id]; !ok {
			continue
		}
		if acc, ok := outByID[id]; ok && acc != nil {
			out = append(out, acc)
		}
	}

	return out, nil
}

// ExistsByID 检查指定 ID 的账号是否存在。
// 相比 GetByID，此方法性能更优，因为：
//   - 使用 Exist() 方法生成 SELECT EXISTS 查询，只返回布尔值
//   - 不加载完整的账号实体及其关联数据（Groups、Proxy 等）
//   - 适用于删除前的存在性检查等只需判断有无的场景
func (r *accountRepository) ExistsByID(ctx context.Context, id int64) (bool, error) {
	exists, err := r.client.Account.Query().Where(dbaccount.IDEQ(id)).Exist(ctx)
	if err != nil {
		return false, err
	}
	return exists, nil
}

func (r *accountRepository) GetByCRSAccountID(ctx context.Context, crsAccountID string) (*service.Account, error) {
	if crsAccountID == "" {
		return nil, nil
	}

	// 使用 sqljson.ValueEQ 生成 JSON 路径过滤，避免手写 SQL 片段导致语法兼容问题。
	m, err := r.client.Account.Query().
		Where(func(s *entsql.Selector) {
			s.Where(sqljson.ValueEQ(dbaccount.FieldExtra, crsAccountID, sqljson.Path("crs_account_id")))
		}).
		Only(ctx)
	if err != nil {
		if dbent.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}

	accounts, err := r.accountsToService(ctx, []*dbent.Account{m})
	if err != nil {
		return nil, err
	}
	if len(accounts) == 0 {
		return nil, nil
	}
	return &accounts[0], nil
}

func (r *accountRepository) ListCRSAccountIDs(ctx context.Context) (map[string]int64, error) {
	rows, err := r.sql.QueryContext(ctx, `
		SELECT id, extra->>'crs_account_id'
		FROM accounts
		WHERE deleted_at IS NULL
			AND parent_account_id IS NULL
			AND extra->>'crs_account_id' IS NOT NULL
			AND extra->>'crs_account_id' != ''
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	result := make(map[string]int64)
	for rows.Next() {
		var id int64
		var crsID string
		if err := rows.Scan(&id, &crsID); err != nil {
			return nil, err
		}
		result[crsID] = id
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

// ListShadowsByParent 返回指定母账号的所有 spark 维度影子账号列表。
func (r *accountRepository) ListShadowsByParent(ctx context.Context, parentID int64) ([]*service.Account, error) {
	if scoped := r.accountTransactionScope(ctx); scoped != r {
		return scoped.ListShadowsByParent(ctx, parentID)
	}
	shadows, err := r.client.Account.Query().
		Where(
			dbaccount.ParentAccountIDEQ(parentID),
			dbaccount.QuotaDimensionEQ(dbaccount.QuotaDimensionSpark),
			dbaccount.DeletedAtIsNil(),
		).
		All(ctx)
	if err != nil {
		return nil, translatePersistenceError(err, nil, nil)
	}

	accounts := make([]*service.Account, len(shadows))
	for i, shadow := range shadows {
		accounts[i] = accountEntityToService(shadow)
	}
	return accounts, nil
}

func (r *accountRepository) Update(ctx context.Context, account *service.Account) error {
	if scoped := r.accountTransactionScope(ctx); scoped != r {
		return scoped.Update(ctx, account)
	}
	if account == nil {
		return nil
	}
	schedulable := account.Schedulable
	if account.Status == service.StatusError {
		schedulable = false
	}

	client := r.client
	tx, err := client.Tx(ctx)
	if err != nil && !errors.Is(err, dbent.ErrTxStarted) {
		return err
	}
	if tx != nil {
		defer func() { _ = tx.Rollback() }()
		client = tx.Client()
	}
	// Preserve sync-owned JSON and OpenCode managed usage state under the same
	// row lock as the edit. A service-level merge from the pre-edit read can
	// still race catalog CAS or concurrent usage refresh writes.
	current, err := client.Account.Query().Where(dbaccount.IDEQ(account.ID)).
		Select(dbaccount.FieldPlatform, dbaccount.FieldType, dbaccount.FieldCredentials, dbaccount.FieldProxyID, dbaccount.FieldExtra).
		ForUpdate().Only(ctx)
	if err != nil {
		return translatePersistenceError(err, service.ErrAccountNotFound, nil)
	}
	builder := client.Account.UpdateOneID(account.ID).
		SetName(account.Name).
		SetNillableNotes(account.Notes).
		SetPlatform(account.Platform).
		SetType(account.Type).
		SetCredentials(normalizeJSONMap(service.SanitizeStoredCredentials(account.Credentials))).
		SetExtra(normalizeJSONMap(mergeOpenCodeGoManagedExtraForUpdate(account, current, mergeAccountExtraForUpdate(account.Extra, current.Extra)))).
		SetConcurrency(account.Concurrency).
		SetPriority(account.Priority).
		SetStatus(account.Status).
		SetErrorMessage(account.ErrorMessage).
		SetSchedulable(schedulable).
		SetAutoPauseOnExpired(account.AutoPauseOnExpired)

	if account.RateMultiplier != nil {
		builder.SetRateMultiplier(*account.RateMultiplier)
	}
	if account.UpstreamCostMultiplier != nil {
		builder.SetUpstreamCostMultiplier(*account.UpstreamCostMultiplier)
	} else {
		builder.ClearUpstreamCostMultiplier()
	}
	if account.UpstreamCostMultiplierUpdatedAt != nil {
		builder.SetUpstreamCostMultiplierUpdatedAt(*account.UpstreamCostMultiplierUpdatedAt)
	} else {
		builder.ClearUpstreamCostMultiplierUpdatedAt()
	}
	if account.LoadFactor != nil {
		builder.SetLoadFactor(*account.LoadFactor)
	} else {
		builder.ClearLoadFactor()
	}

	if account.ProxyID != nil {
		builder.SetProxyID(*account.ProxyID)
	} else {
		builder.ClearProxyID()
	}
	if account.LastUsedAt != nil {
		builder.SetLastUsedAt(*account.LastUsedAt)
	} else {
		builder.ClearLastUsedAt()
	}
	if account.ExpiresAt != nil {
		builder.SetExpiresAt(*account.ExpiresAt)
	} else {
		builder.ClearExpiresAt()
	}
	if account.RateLimitedAt != nil {
		builder.SetRateLimitedAt(*account.RateLimitedAt)
	} else {
		builder.ClearRateLimitedAt()
	}
	if account.RateLimitResetAt != nil {
		builder.SetRateLimitResetAt(*account.RateLimitResetAt)
	} else {
		builder.ClearRateLimitResetAt()
	}
	if account.OverloadUntil != nil {
		builder.SetOverloadUntil(*account.OverloadUntil)
	} else {
		builder.ClearOverloadUntil()
	}
	if account.SessionWindowStart != nil {
		builder.SetSessionWindowStart(*account.SessionWindowStart)
	} else {
		builder.ClearSessionWindowStart()
	}
	if account.SessionWindowEnd != nil {
		builder.SetSessionWindowEnd(*account.SessionWindowEnd)
	} else {
		builder.ClearSessionWindowEnd()
	}
	if account.SessionWindowStatus != "" {
		builder.SetSessionWindowStatus(account.SessionWindowStatus)
	} else {
		builder.ClearSessionWindowStatus()
	}
	if account.Notes == nil {
		builder.ClearNotes()
	}

	builder.SetQuotaDimension(dbaccount.QuotaDimension(account.QuotaDimensionOrDefault()))
	builder.SetNillableParentAccountID(account.ParentAccountID)

	updated, err := builder.Save(ctx)
	if err != nil {
		return translatePersistenceError(err, service.ErrAccountNotFound, nil)
	}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	account.UpdatedAt = updated.UpdatedAt
	account.Extra = updated.Extra
	if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountChanged, &account.ID, nil, buildSchedulerGroupPayload(account.GroupIDs)); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue account update failed: account=%d err=%v", account.ID, err)
	}
	// 普通账号编辑（如 model_mapping / credentials）也需要立即刷新单账号快照，
	// 否则网关在 outbox worker 延迟或异常时仍可能读到旧配置。
	r.syncSchedulerAccountSnapshot(ctx, account.ID)
	return nil
}

func (r *accountRepository) SaveOAuthCredentials(ctx context.Context, existing *service.Account, credentials, extra map[string]any, invalidate func() error) error {
	if existing == nil || existing.ID <= 0 {
		return service.ErrAccountNilInput
	}
	if r == nil || r.client == nil || r.sql == nil {
		return errors.New("account repository is not configured")
	}

	if scoped := r.accountTransactionScope(ctx); scoped != r {
		return scoped.SaveOAuthCredentials(ctx, existing, credentials, extra, invalidate)
	}

	tx, err := r.client.Tx(ctx)
	if err != nil && !errors.Is(err, dbent.ErrTxStarted) {
		return err
	}
	client := r.client
	if tx != nil {
		defer func() { _ = tx.Rollback() }()
		client = tx.Client()
	}

	current, err := client.Account.Query().Where(
		dbaccount.IDEQ(existing.ID),
		dbaccount.DeletedAtIsNil(),
	).ForUpdate().Only(ctx)
	if err != nil {
		return translatePersistenceError(err, service.ErrAccountNotFound, nil)
	}
	if !reflect.DeepEqual(normalizeJSONMap(existing.Credentials), normalizeJSONMap(current.Credentials)) {
		return service.ErrOAuthCredentialsChanged
	}

	mergedCredentials := service.SanitizeStoredCredentials(service.MergeCredentials(current.Credentials, credentials))
	mergedExtra := maps.Clone(current.Extra)
	if mergedExtra == nil {
		mergedExtra = make(map[string]any)
	}
	for key, value := range extra {
		if value == nil {
			delete(mergedExtra, key)
			continue
		}
		mergedExtra[key] = value
	}

	if _, err := client.Account.UpdateOneID(existing.ID).
		SetCredentials(normalizeJSONMap(mergedCredentials)).
		SetExtra(normalizeJSONMap(mergedExtra)).
		SetStatus(service.StatusActive).
		SetErrorMessage("").
		ClearTempUnschedulableUntil().
		ClearTempUnschedulableReason().
		Save(ctx); err != nil {
		return translatePersistenceError(err, service.ErrAccountNotFound, nil)
	}
	if invalidate != nil {
		if err := invalidate(); err != nil {
			return err
		}
	}
	if err := enqueueSchedulerOutbox(ctx, client, service.SchedulerOutboxEventAccountChanged, &existing.ID, nil, nil); err != nil {
		return err
	}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	if dbent.TxFromContext(ctx) == nil {
		r.syncSchedulerAccountSnapshot(ctx, existing.ID)
	}
	return nil
}

func (r *accountRepository) UpdateCredentials(ctx context.Context, id int64, credentials map[string]any) error {
	if scoped := r.accountTransactionScope(ctx); scoped != r {
		return scoped.UpdateCredentials(ctx, id, credentials)
	}
	normalized := normalizeJSONMap(service.SanitizeStoredCredentials(credentials))
	payload, err := json.Marshal(normalized)
	if err != nil {
		return err
	}
	res, err := clientFromContext(ctx, r.client).ExecContext(ctx, updateAccountCredentialsSQL, string(payload), id)
	if err != nil {
		return translatePersistenceError(err, service.ErrAccountNotFound, nil)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return service.ErrAccountNotFound
	}
	r.syncSchedulerAccountSnapshot(ctx, id)
	return nil
}

const updateAccountCredentialsSQL = `
	UPDATE accounts
	SET
		credentials = $1::jsonb,
		extra = CASE
			WHEN type = 'apikey'
				AND credentials IS DISTINCT FROM $1::jsonb
				AND (
					(platform = 'opencode_go'
						AND COALESCE(btrim(credentials ->> 'account_mode') <> 'zen', true))
					OR (platform IN (` + opencodeGoUsageMountPlatformsSQL + `)
						AND ` + opencodeGoBaseURLMatchSQLPrefix + `credentials ->> 'base_url'` + opencodeGoBaseURLMatchSQLSuffix + `)
				)
				AND (
					credentials -> 'api_key' IS DISTINCT FROM $1::jsonb -> 'api_key'
					OR (platform = 'opencode_go'
						AND COALESCE(btrim($1::jsonb ->> 'account_mode') <> 'zen', true) IS NOT TRUE)
					OR (platform IN (` + opencodeGoUsageMountPlatformsSQL + `)
						AND (` + opencodeGoBaseURLMatchSQLPrefix + `$1::jsonb ->> 'base_url'` + opencodeGoBaseURLMatchSQLSuffix + `) IS NOT TRUE)
				)
			THEN COALESCE(extra, '{}'::jsonb)
				- 'opencode_go_usage_auto_refresh'
				- 'opencode_go_usage_snapshot'
			ELSE extra
		END,
		updated_at = NOW()
	WHERE id = $2 AND deleted_at IS NULL
`

func (r *accountRepository) Delete(ctx context.Context, id int64) error {
	if scoped := r.accountTransactionScope(ctx); scoped != r {
		return scoped.Delete(ctx, id)
	}
	groupIDs, err := r.loadAccountGroupIDs(ctx, id)
	if err != nil {
		return err
	}
	// 使用事务保证账号与关联分组的删除原子性
	tx, err := r.client.Tx(ctx)
	if err != nil && !errors.Is(err, dbent.ErrTxStarted) {
		return err
	}

	var txClient *dbent.Client
	if err == nil {
		defer func() { _ = tx.Rollback() }()
		txClient = tx.Client()
	} else {
		// 已处于外部事务中（ErrTxStarted），复用当前 client
		txClient = r.client
	}

	if _, err := txClient.AccountGroup.Delete().Where(dbaccountgroup.AccountIDEQ(id)).Exec(ctx); err != nil {
		return err
	}
	if _, err := txClient.ExecContext(ctx, "DELETE FROM scheduled_test_plans WHERE account_id = $1", id); err != nil {
		return err
	}
	if _, err := txClient.Account.Delete().Where(dbaccount.IDEQ(id)).Exec(ctx); err != nil {
		return err
	}

	if tx != nil {
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	r.deleteSchedulerAccountSnapshot(ctx, id)
	if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountChanged, &id, nil, buildSchedulerGroupPayload(groupIDs)); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue account delete failed: account=%d err=%v", id, err)
	}
	return nil
}

func (r *accountRepository) List(ctx context.Context, params pagination.PaginationParams) ([]service.Account, *pagination.PaginationResult, error) {
	return r.ListWithFilters(ctx, params, "", "", "", "", 0, "")
}

func (r *accountRepository) accountListFilteredQuery(platform, accountType, status, search string, groupID int64, privacyMode string) *dbent.AccountQuery {
	q := r.client.Account.Query()

	if platform != "" {
		q = q.Where(dbaccount.PlatformEQ(platform))
	}
	if accountType != "" {
		q = q.Where(dbaccount.TypeEQ(accountType))
	}
	if status != "" {
		switch status {
		case service.StatusActive:
			q = q.Where(
				dbaccount.StatusEQ(status),
				dbaccount.SchedulableEQ(true),
				dbaccount.Or(
					dbaccount.RateLimitResetAtIsNil(),
					dbaccount.RateLimitResetAtLTE(time.Now()),
				),
				dbpredicate.Account(func(s *entsql.Selector) {
					col := s.C("temp_unschedulable_until")
					s.Where(entsql.Or(
						entsql.IsNull(col),
						entsql.LTE(col, entsql.Expr("NOW()")),
					))
				}),
			)
		case "rate_limited":
			q = q.Where(
				dbaccount.StatusEQ(service.StatusActive),
				dbaccount.RateLimitResetAtGT(time.Now()),
				dbpredicate.Account(func(s *entsql.Selector) {
					col := s.C("temp_unschedulable_until")
					s.Where(entsql.Or(
						entsql.IsNull(col),
						entsql.LTE(col, entsql.Expr("NOW()")),
					))
				}),
			)
		case "temp_unschedulable":
			q = q.Where(
				dbaccount.StatusEQ(service.StatusActive),
				dbpredicate.Account(func(s *entsql.Selector) {
					col := s.C("temp_unschedulable_until")
					s.Where(entsql.And(
						entsql.Not(entsql.IsNull(col)),
						entsql.GT(col, entsql.Expr("NOW()")),
					))
				}),
			)
		case "unschedulable":
			q = q.Where(
				dbaccount.StatusEQ(service.StatusActive),
				dbaccount.SchedulableEQ(false),
				dbaccount.Or(
					dbaccount.RateLimitResetAtIsNil(),
					dbaccount.RateLimitResetAtLTE(time.Now()),
				),
				dbpredicate.Account(func(s *entsql.Selector) {
					col := s.C("temp_unschedulable_until")
					s.Where(entsql.Or(
						entsql.IsNull(col),
						entsql.LTE(col, entsql.Expr("NOW()")),
					))
				}),
			)
		default:
			q = q.Where(dbaccount.StatusEQ(status))
		}
	}
	if search != "" {
		q = q.Where(dbaccount.NameContainsFold(search))
	}
	if groupID == service.AccountListGroupUngrouped {
		q = q.Where(dbaccount.Not(dbaccount.HasAccountGroups()))
	} else if groupID > 0 {
		q = q.Where(dbaccount.HasAccountGroupsWith(dbaccountgroup.GroupIDEQ(groupID)))
	}
	if privacyMode != "" {
		q = q.Where(dbpredicate.Account(func(s *entsql.Selector) {
			path := sqljson.Path("privacy_mode")
			switch privacyMode {
			case service.AccountPrivacyModeUnsetFilter:
				s.Where(entsql.Or(
					entsql.Not(sqljson.HasKey(dbaccount.FieldExtra, path)),
					sqljson.ValueEQ(dbaccount.FieldExtra, "", path),
				))
			default:
				s.Where(sqljson.ValueEQ(dbaccount.FieldExtra, privacyMode, path))
			}
		}))
	}

	return q
}

func accountListSkipsGroups(ctx context.Context) bool {
	return service.AccountListSkipsGroups(ctx)
}

// accountListLiteColumns returns every account column except the ones the lite
// admin list never reads. credentials is the large secret payload and is
// dropped so it is never fetched from the database for list rows.
func accountListLiteColumns() []string {
	omit := map[string]struct{}{
		dbaccount.FieldCredentials:           {},
		dbaccount.FieldProxyFallbackOriginID: {},
		dbaccount.FieldDeletedAt:             {},
	}
	cols := make([]string, 0, len(dbaccount.Columns))
	for _, col := range dbaccount.Columns {
		if _, skip := omit[col]; skip {
			continue
		}
		cols = append(cols, col)
	}
	return cols
}

func (r *accountRepository) ListWithFilters(ctx context.Context, params pagination.PaginationParams, platform, accountType, status, search string, groupID int64, privacyMode string) ([]service.Account, *pagination.PaginationResult, error) {
	q := r.accountListFilteredQuery(platform, accountType, status, search, groupID, privacyMode)

	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, nil, err
	}

	accountsQuery := q.
		Offset(params.Offset()).
		Limit(params.Limit())
	for _, order := range accountListOrder(params) {
		accountsQuery = accountsQuery.Order(order)
	}
	if accountListSkipsGroups(ctx) {
		// The lite list never exposes credentials, so the SQL must not read them.
		accountsQuery.Select(accountListLiteColumns()...)
	}

	accounts, err := accountsQuery.All(ctx)
	if err != nil {
		return nil, nil, err
	}

	outAccounts, err := r.accountsToService(ctx, accounts)
	if err != nil {
		return nil, nil, err
	}
	return outAccounts, paginationResultFromTotal(int64(total), params), nil
}

// ListOpsAccountsForStats returns only the 11 account fields required by Ops
// real-time concurrency and availability stats, filtered in the DB by platform
// and group with stable ID ordering.
func (r *accountRepository) ListOpsAccountsForStats(ctx context.Context, platformFilter string, groupIDFilter *int64) ([]service.Account, error) {
	if r == nil || r.client == nil {
		return []service.Account{}, nil
	}

	q := r.client.Account.Query()
	if platformFilter = strings.TrimSpace(platformFilter); platformFilter != "" {
		q = q.Where(dbaccount.PlatformEQ(platformFilter))
	}
	if groupIDFilter != nil && *groupIDFilter > 0 {
		q = q.Where(dbaccount.HasAccountGroupsWith(dbaccountgroup.GroupIDEQ(*groupIDFilter)))
	}

	accounts, err := q.
		Select(
			dbaccount.FieldID,
			dbaccount.FieldName,
			dbaccount.FieldPlatform,
			dbaccount.FieldConcurrency,
			dbaccount.FieldLoadFactor,
			dbaccount.FieldStatus,
			dbaccount.FieldErrorMessage,
			dbaccount.FieldSchedulable,
			dbaccount.FieldRateLimitResetAt,
			dbaccount.FieldOverloadUntil,
			dbaccount.FieldTempUnschedulableUntil,
		).
		Order(dbent.Asc(dbaccount.FieldID)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	return r.accountsToService(ctx, accounts)
}

func accountListOrder(params pagination.PaginationParams) []func(*entsql.Selector) {
	sortBy := strings.ToLower(strings.TrimSpace(params.SortBy))
	sortOrder := params.NormalizedSortOrder(pagination.SortOrderAsc)

	field := dbaccount.FieldName
	defaultOrder := true
	switch sortBy {
	case "", "name":
		field = dbaccount.FieldName
	case "id":
		field = dbaccount.FieldID
		defaultOrder = false
	case "status":
		field = dbaccount.FieldStatus
		defaultOrder = false
	case "schedulable":
		field = dbaccount.FieldSchedulable
		defaultOrder = false
	case "priority":
		field = dbaccount.FieldPriority
		defaultOrder = false
	case "rate_multiplier":
		field = dbaccount.FieldRateMultiplier
		defaultOrder = false
	case "last_used_at":
		field = dbaccount.FieldLastUsedAt
		defaultOrder = false
	case "expires_at":
		field = dbaccount.FieldExpiresAt
		defaultOrder = false
	case "created_at":
		field = dbaccount.FieldCreatedAt
		defaultOrder = false
	}

	if sortOrder == pagination.SortOrderDesc {
		return []func(*entsql.Selector){dbent.Desc(field), dbent.Desc(dbaccount.FieldID)}
	}
	if defaultOrder {
		return []func(*entsql.Selector){dbent.Asc(dbaccount.FieldName), dbent.Asc(dbaccount.FieldID)}
	}
	return []func(*entsql.Selector){dbent.Asc(field), dbent.Asc(dbaccount.FieldID)}
}

func (r *accountRepository) ListByGroup(ctx context.Context, groupID int64) ([]service.Account, error) {
	accounts, err := r.queryAccountsByGroup(ctx, groupID, accountGroupQueryOptions{
		status: service.StatusActive,
	})
	if err != nil {
		return nil, err
	}
	return accounts, nil
}

var _ service.CompositeOwnershipRepository = (*accountRepository)(nil)

// ListByGroupForCompositeOwnership includes every non-deleted binding regardless
// of account availability. Only account selection should filter by status.
func (r *accountRepository) ListByGroupForCompositeOwnership(ctx context.Context, groupID int64) ([]service.Account, error) {
	return r.queryAccountsByGroup(ctx, groupID, accountGroupQueryOptions{})
}

func (r *accountRepository) ListCatalogEligibleByGroupIDs(ctx context.Context, groupIDs []int64) (map[int64][]*service.Account, error) {
	result := make(map[int64][]*service.Account, len(groupIDs))
	if len(groupIDs) == 0 {
		return result, nil
	}
	now := time.Now()
	entries, err := r.client.AccountGroup.Query().
		Where(
			dbaccountgroup.GroupIDIn(groupIDs...),
			dbaccountgroup.HasAccountWith(
				dbaccount.DeletedAtIsNil(),
				dbaccount.StatusEQ(service.StatusActive),
				dbaccount.SchedulableEQ(true),
				notExpiredPredicate(now),
			),
		).
		Order(dbaccountgroup.ByGroupID(), dbaccountgroup.ByPriority(), dbaccountgroup.ByAccountField(dbaccount.FieldPriority)).
		WithAccount().
		All(ctx)
	if err != nil {
		return nil, err
	}
	entities := make([]*dbent.Account, 0, len(entries))
	seen := make(map[int64]*service.Account)
	for _, entry := range entries {
		if entry.Edges.Account != nil {
			entities = append(entities, entry.Edges.Account)
		}
	}
	converted, err := r.accountsToService(ctx, entities)
	if err != nil {
		return nil, err
	}
	for i := range converted {
		account := converted[i]
		copyAccount := account
		seen[account.ID] = &copyAccount
	}
	for _, entry := range entries {
		if account := seen[entry.AccountID]; account != nil {
			result[entry.GroupID] = append(result[entry.GroupID], account)
		}
	}
	return result, nil
}

func (r *accountRepository) ListOAuthRefreshCandidatePage(ctx context.Context, options service.OAuthRefreshPageOptions) (*service.OAuthRefreshCandidatePage, error) {
	if r.sql == nil {
		return nil, errors.New("account repository SQL executor not configured")
	}
	if len(options.Platforms) == 0 {
		return nil, errors.New("oauth refresh candidate platforms cannot be empty")
	}
	if options.AfterID < 0 {
		return nil, errors.New("oauth refresh candidate cursor cannot be negative")
	}
	if options.Limit <= 0 || options.Limit > 1000 {
		return nil, errors.New("oauth refresh candidate page limit must be between 1 and 1000")
	}
	// Paused active accounts still need live credentials for admin usage probes.
	// IS NOT TRUE retains healthy accounts with NULL cooldown fields.
	query := `
		SELECT id
		FROM accounts
		WHERE deleted_at IS NULL
			AND platform = ANY($1)
			AND id > $2`
	if options.ActiveOnly {
		query += ` AND status = 'active'`
	}
	if options.IncludeSetupToken {
		query += ` AND type IN ('oauth', 'setup-token')`
	} else {
		query += ` AND type = 'oauth'`
	}
	if options.RequireRefreshToken {
		query += ` AND credentials ? 'refresh_token' AND btrim(credentials->>'refresh_token') <> ''`
	}
	if options.ExcludeRetryCooldown {
		query += ` AND (temp_unschedulable_until > NOW() AND temp_unschedulable_reason LIKE 'token refresh retry exhausted:%') IS NOT TRUE`
	}
	query += ` ORDER BY id ASC LIMIT $3`

	rows, err := r.sql.QueryContext(ctx, query, pq.Array(options.Platforms), options.AfterID, options.Limit+1)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	ids := make([]int64, 0, options.Limit+1)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return &service.OAuthRefreshCandidatePage{Accounts: []service.Account{}}, nil
	}
	hasMore := len(ids) > options.Limit
	if hasMore {
		ids = ids[:options.Limit]
	}
	accounts, err := r.GetByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]*service.Account, len(accounts))
	for _, account := range accounts {
		if account != nil {
			byID[account.ID] = account
		}
	}
	out := make([]service.Account, 0, len(accounts))
	for _, id := range ids {
		if account := byID[id]; account != nil {
			out = append(out, *account)
		}
	}
	return &service.OAuthRefreshCandidatePage{
		Accounts:    out,
		NextAfterID: ids[len(ids)-1],
		HasMore:     hasMore,
	}, nil
}

func (r *accountRepository) SetGrokOAuthErrorIfCredentialsUnchanged(ctx context.Context, id int64, expectedCredentials map[string]any, expectedProxyID *int64, errorMsg string) (bool, error) {
	expectedJSON, err := marshalGrokCredentialsForCAS(r, expectedCredentials)
	if err != nil {
		return false, err
	}
	return r.execGrokCredentialCAS(ctx, id, `
		WITH updated AS (
		UPDATE accounts AS a SET status = $1, error_message = $2, schedulable = FALSE, updated_at = NOW()
		WHERE a.id = $3 AND a.deleted_at IS NULL AND a.platform = $4 AND a.type = $5
			AND a.status = $6 AND a.credentials = $7::jsonb AND a.proxy_id IS NOT DISTINCT FROM $8
			AND NULLIF(BTRIM(a.credentials->>'refresh_token'), '') IS NULL
		RETURNING a.id)
		INSERT INTO scheduler_outbox (event_type, account_id, group_id, payload)
		SELECT $9, updated.id, NULL, NULL FROM updated`,
		service.StatusError, errorMsg, id, service.PlatformGrok, service.AccountTypeOAuth,
		service.StatusActive, expectedJSON, expectedProxyID, service.SchedulerOutboxEventAccountChanged)
}

func (r *accountRepository) UpdateGrokOAuthCredentialsIfUnchanged(ctx context.Context, id int64, expectedCredentials map[string]any, expectedProxyID *int64, credentials map[string]any) (bool, error) {
	expectedJSON, err := marshalGrokCredentialsForCAS(r, expectedCredentials)
	if err != nil {
		return false, err
	}
	credentialsJSON, err := marshalGrokCredentialsForCAS(r, service.SanitizeStoredCredentials(credentials))
	if err != nil {
		return false, err
	}
	return r.execGrokCredentialCAS(ctx, id, `
		WITH updated AS (
		UPDATE accounts AS a SET credentials = $1::jsonb, updated_at = NOW()
		WHERE a.id = $2 AND a.deleted_at IS NULL AND a.platform = $3 AND a.type = $4
			AND a.credentials = $5::jsonb AND a.proxy_id IS NOT DISTINCT FROM $6
		RETURNING a.id)
		INSERT INTO scheduler_outbox (event_type, account_id, group_id, payload)
		SELECT $7, updated.id, NULL, NULL FROM updated`,
		credentialsJSON, id, service.PlatformGrok, service.AccountTypeOAuth, expectedJSON,
		expectedProxyID, service.SchedulerOutboxEventAccountChanged)
}

func (r *accountRepository) SetGrokOAuthRefreshErrorIfCredentialsUnchanged(ctx context.Context, id int64, expectedCredentials map[string]any, expectedProxyID *int64, errorMsg string) (bool, error) {
	expectedJSON, err := marshalGrokCredentialsForCAS(r, expectedCredentials)
	if err != nil {
		return false, err
	}
	return r.execGrokCredentialCAS(ctx, id, `
		WITH updated AS (
		UPDATE accounts AS a SET status = $1, error_message = $2, schedulable = FALSE, updated_at = NOW()
		WHERE a.id = $3 AND a.deleted_at IS NULL AND a.platform = $4 AND a.type = $5
			AND a.status = $6 AND a.credentials = $7::jsonb AND a.proxy_id IS NOT DISTINCT FROM $8
		RETURNING a.id)
		INSERT INTO scheduler_outbox (event_type, account_id, group_id, payload)
		SELECT $9, updated.id, NULL, NULL FROM updated`,
		service.StatusError, errorMsg, id, service.PlatformGrok, service.AccountTypeOAuth,
		service.StatusActive, expectedJSON, expectedProxyID, service.SchedulerOutboxEventAccountChanged)
}

func (r *accountRepository) SetGrokOAuthRefreshTempUnschedulableIfCredentialsUnchanged(ctx context.Context, id int64, expectedCredentials map[string]any, expectedProxyID *int64, until time.Time, reason string) (bool, error) {
	expectedJSON, err := marshalGrokCredentialsForCAS(r, expectedCredentials)
	if err != nil {
		return false, err
	}
	return r.execGrokCredentialCAS(ctx, id, `
		WITH updated AS (
		UPDATE accounts AS a SET temp_unschedulable_until = $1, temp_unschedulable_reason = $2, updated_at = NOW()
		WHERE a.id = $3 AND a.deleted_at IS NULL AND a.platform = $4 AND a.type = $5
			AND a.status = $6 AND a.credentials = $7::jsonb AND a.proxy_id IS NOT DISTINCT FROM $8
			AND (a.temp_unschedulable_until IS NULL OR a.temp_unschedulable_until < $1)
		RETURNING a.id)
		INSERT INTO scheduler_outbox (event_type, account_id, group_id, payload)
		SELECT $9, updated.id, NULL, NULL FROM updated`,
		until, reason, id, service.PlatformGrok, service.AccountTypeOAuth,
		service.StatusActive, expectedJSON, expectedProxyID, service.SchedulerOutboxEventAccountChanged)
}

// The request-path mutation must still match a schedulable account when the
// UPDATE obtains its row lock. This guards changes after the service's reread.
const grokRequestCredentialCASPredicate = `
	WHERE a.id = $3
		AND a.deleted_at IS NULL
		AND a.status = $4
		AND a.platform = $5
		AND a.type = $6
		AND a.schedulable IS TRUE
		AND (a.temp_unschedulable_until IS NULL OR a.temp_unschedulable_until <= NOW())
		AND (a.rate_limit_reset_at IS NULL OR a.rate_limit_reset_at <= NOW())
		AND (a.overload_until IS NULL OR a.overload_until <= NOW())
		AND (a.auto_pause_on_expired IS NOT TRUE OR a.expires_at IS NULL OR a.expires_at > NOW())
		AND a.credentials = $7::jsonb
		AND a.proxy_id IS NOT DISTINCT FROM $8`

func (r *accountRepository) SetGrokCredentialErrorIfMatch(ctx context.Context, id int64, snapshot service.GrokCredentialMutationSnapshot, errorMsg string) (bool, error) {
	return r.execGrokCredentialCAS(ctx, id, `
		WITH updated AS (
		UPDATE accounts AS a SET status = $1, error_message = $2, schedulable = FALSE, updated_at = NOW()`+
		grokRequestCredentialCASPredicate+`
			AND ($2 <> $9 OR (
				a.proxy_id IS NOT NULL AND NOT EXISTS (
					SELECT 1 FROM proxies p WHERE p.id = a.proxy_id AND p.deleted_at IS NULL
				)
			))
		RETURNING a.id)
		INSERT INTO scheduler_outbox (event_type, account_id, group_id, payload)
		SELECT $10, updated.id, NULL, NULL FROM updated`,
		service.StatusError, errorMsg, id, service.StatusActive, service.PlatformGrok, service.AccountTypeOAuth,
		snapshot.CredentialsJSON, snapshot.ProxyID, string(service.GrokCredentialReasonProxyInvalid), service.SchedulerOutboxEventAccountChanged)
}

func (r *accountRepository) SetGrokCredentialTempUnschedulableIfMatch(ctx context.Context, id int64, snapshot service.GrokCredentialMutationSnapshot, until time.Time, reason string) (bool, error) {
	return r.execGrokCredentialCAS(ctx, id, `
		WITH updated AS (
		UPDATE accounts AS a
		SET temp_unschedulable_until = GREATEST(a.temp_unschedulable_until, $1),
			temp_unschedulable_reason = $2, updated_at = NOW()`+
		grokRequestCredentialCASPredicate+`
		RETURNING a.id)
		INSERT INTO scheduler_outbox (event_type, account_id, group_id, payload)
		SELECT $9, updated.id, NULL, NULL FROM updated`,
		until, reason, id, service.StatusActive, service.PlatformGrok, service.AccountTypeOAuth,
		snapshot.CredentialsJSON, snapshot.ProxyID, service.SchedulerOutboxEventAccountChanged)
}

func marshalGrokCredentialsForCAS(r *accountRepository, credentials map[string]any) (string, error) {
	if r == nil || r.sql == nil {
		return "", errors.New("account repository SQL executor is not configured")
	}
	body, err := json.Marshal(normalizeJSONMap(credentials))
	return string(body), err
}

func (r *accountRepository) execGrokCredentialCAS(ctx context.Context, id int64, query string, args ...any) (bool, error) {
	executor := r.sql
	if tx := dbent.TxFromContext(ctx); tx != nil {
		executor = tx
	}
	result, err := executor.ExecContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil || rowsAffected == 0 {
		return false, err
	}
	r.syncSchedulerAccountSnapshotDetached(ctx, id)
	return true, nil
}

func (r *accountRepository) ListActive(ctx context.Context) ([]service.Account, error) {
	accounts, err := r.client.Account.Query().
		Where(dbaccount.StatusEQ(service.StatusActive)).
		Order(dbent.Asc(dbaccount.FieldPriority)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	return r.accountsToService(ctx, accounts)
}

func (r *accountRepository) ListByPlatform(ctx context.Context, platform string) ([]service.Account, error) {
	accounts, err := r.client.Account.Query().
		Where(
			dbaccount.PlatformEQ(platform),
			dbaccount.StatusEQ(service.StatusActive),
		).
		Order(dbent.Asc(dbaccount.FieldPriority)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	return r.accountsToService(ctx, accounts)
}

func (r *accountRepository) UpdateLastUsed(ctx context.Context, id int64) error {
	now := time.Now()
	_, err := r.client.Account.Update().
		Where(dbaccount.IDEQ(id)).
		SetLastUsedAt(now).
		Save(ctx)
	if err != nil {
		return err
	}
	payload := map[string]any{
		"last_used": map[string]int64{
			strconv.FormatInt(id, 10): now.Unix(),
		},
	}
	if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountLastUsed, &id, nil, payload); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue last used failed: account=%d err=%v", id, err)
	}
	return nil
}

func (r *accountRepository) BatchUpdateLastUsed(ctx context.Context, updates map[int64]time.Time) error {
	if len(updates) == 0 {
		return nil
	}

	ids := make([]int64, 0, len(updates))
	args := make([]any, 0, len(updates)*2+1)
	caseSQL := "UPDATE accounts SET last_used_at = CASE id"

	idx := 1
	for id, ts := range updates {
		caseSQL += " WHEN $" + itoa(idx) + " THEN $" + itoa(idx+1) + "::timestamptz"
		args = append(args, id, ts)
		ids = append(ids, id)
		idx += 2
	}

	caseSQL += " END, updated_at = NOW() WHERE id = ANY($" + itoa(idx) + ") AND deleted_at IS NULL"
	args = append(args, pq.Array(ids))

	_, err := r.sql.ExecContext(ctx, caseSQL, args...)
	if err != nil {
		return err
	}
	lastUsedPayload := make(map[string]int64, len(updates))
	for id, ts := range updates {
		lastUsedPayload[strconv.FormatInt(id, 10)] = ts.Unix()
	}
	payload := map[string]any{"last_used": lastUsedPayload}
	if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountLastUsed, nil, nil, payload); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue batch last used failed: err=%v", err)
	}
	return nil
}

func (r *accountRepository) SetError(ctx context.Context, id int64, errorMsg string) error {
	_, err := r.client.Account.Update().
		Where(dbaccount.IDEQ(id)).
		SetStatus(service.StatusError).
		SetErrorMessage(errorMsg).
		SetSchedulable(false).
		Save(ctx)
	if err != nil {
		return err
	}
	if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue set error failed: account=%d err=%v", id, err)
	}
	r.syncSchedulerAccountSnapshot(ctx, id)
	return nil
}

// syncSchedulerAccountSnapshot 在账号状态变更时主动同步快照到调度器缓存。
// 当账号被设置为错误、禁用、不可调度或临时不可调度时调用，
// 确保调度器和粘性会话逻辑能及时感知账号的最新状态，避免继续使用不可用账号。
//
// syncSchedulerAccountSnapshot proactively syncs account snapshot to scheduler cache
// when account status changes. Called when account is set to error, disabled,
// unschedulable, or temporarily unschedulable, ensuring scheduler and sticky session
// logic can promptly detect the latest account state and avoid using unavailable accounts.
func (r *accountRepository) syncSchedulerAccountSnapshot(ctx context.Context, accountID int64) {
	if r == nil || r.schedulerCache == nil || accountID <= 0 {
		return
	}
	if r.snapshotSyncLocks != nil {
		lock, _ := r.snapshotSyncLocks.LoadOrStore(accountID, &sync.Mutex{})
		mu := lock.(*sync.Mutex)
		mu.Lock()
		defer mu.Unlock()
	}
	account, err := r.GetByID(ctx, accountID)
	if err != nil {
		logger.LegacyPrintf("repository.account", "[Scheduler] sync account snapshot read failed: id=%d err=%v", accountID, err)
		return
	}
	if err := r.schedulerCache.SetAccount(ctx, account); err != nil {
		logger.LegacyPrintf("repository.account", "[Scheduler] sync account snapshot write failed: id=%d err=%v", accountID, err)
	}
}

// A request can be cancelled after the SQL mutation has committed. Give the
// best-effort cache sync its own short deadline; the durable outbox is intact.
func (r *accountRepository) syncSchedulerAccountSnapshotDetached(ctx context.Context, accountID int64) {
	if dbent.TxFromContext(ctx) != nil {
		return // Publish only via the durable outbox after an outer transaction commits.
	}
	propagationCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	r.syncSchedulerAccountSnapshot(propagationCtx, accountID)
}

func (r *accountRepository) deleteSchedulerAccountSnapshot(ctx context.Context, accountID int64) {
	if r == nil || r.schedulerCache == nil || accountID <= 0 {
		return
	}
	if err := r.schedulerCache.DeleteAccount(ctx, accountID); err != nil {
		logger.LegacyPrintf("repository.account", "[Scheduler] delete account snapshot failed: id=%d err=%v", accountID, err)
	}
}

func (r *accountRepository) syncSchedulerAccountSnapshots(ctx context.Context, accountIDs []int64) {
	if r == nil || r.schedulerCache == nil || len(accountIDs) == 0 {
		return
	}

	uniqueIDs := make([]int64, 0, len(accountIDs))
	seen := make(map[int64]struct{}, len(accountIDs))
	for _, id := range accountIDs {
		if id <= 0 {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		uniqueIDs = append(uniqueIDs, id)
	}
	if len(uniqueIDs) == 0 {
		return
	}

	accounts, err := r.GetByIDs(ctx, uniqueIDs)
	if err != nil {
		logger.LegacyPrintf("repository.account", "[Scheduler] batch sync account snapshot read failed: count=%d err=%v", len(uniqueIDs), err)
		return
	}

	for _, account := range accounts {
		if account == nil {
			continue
		}
		if err := r.schedulerCache.SetAccount(ctx, account); err != nil {
			logger.LegacyPrintf("repository.account", "[Scheduler] batch sync account snapshot write failed: id=%d err=%v", account.ID, err)
		}
	}
}

func (r *accountRepository) ClearError(ctx context.Context, id int64) error {
	if scoped := r.accountTransactionScope(ctx); scoped != r {
		return scoped.ClearError(ctx, id)
	}
	_, err := r.client.Account.Update().
		Where(dbaccount.IDEQ(id)).
		SetStatus(service.StatusActive).
		SetErrorMessage("").
		Save(ctx)
	if err != nil {
		return err
	}
	if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue clear error failed: account=%d err=%v", id, err)
	}
	r.syncSchedulerAccountSnapshot(ctx, id)
	return nil
}

func (r *accountRepository) AddToGroup(ctx context.Context, accountID, groupID int64, priority int) error {
	client := clientFromContext(ctx, r.client)
	err := withLiveGroupBindings(ctx, client, []int64{groupID}, func(client *dbent.Client) error {
		_, err := client.AccountGroup.Create().SetAccountID(accountID).SetGroupID(groupID).SetPriority(priority).Save(ctx)
		return err
	})
	if err != nil {
		return err
	}
	payload := buildSchedulerGroupPayload([]int64{groupID})
	if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountGroupsChanged, &accountID, nil, payload); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue add to group failed: account=%d group=%d err=%v", accountID, groupID, err)
	}
	return nil
}

func (r *accountRepository) RemoveFromGroup(ctx context.Context, accountID, groupID int64) error {
	_, err := r.client.AccountGroup.Delete().
		Where(
			dbaccountgroup.AccountIDEQ(accountID),
			dbaccountgroup.GroupIDEQ(groupID),
		).
		Exec(ctx)
	if err != nil {
		return err
	}
	payload := buildSchedulerGroupPayload([]int64{groupID})
	if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountGroupsChanged, &accountID, nil, payload); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue remove from group failed: account=%d group=%d err=%v", accountID, groupID, err)
	}
	return nil
}

func (r *accountRepository) GetGroups(ctx context.Context, accountID int64) ([]service.Group, error) {
	groups, err := r.client.Group.Query().
		Where(
			dbgroup.HasAccountsWith(dbaccount.IDEQ(accountID)),
		).
		All(ctx)
	if err != nil {
		return nil, err
	}

	outGroups := make([]service.Group, 0, len(groups))
	for i := range groups {
		outGroups = append(outGroups, *groupEntityToService(groups[i]))
	}
	return outGroups, nil
}

func (r *accountRepository) BindGroups(ctx context.Context, accountID int64, groupIDs []int64) error {
	if scoped := r.accountTransactionScope(ctx); scoped != r {
		return scoped.BindGroups(ctx, accountID, groupIDs)
	}
	if adminaccess.RestrictedFromContext(ctx) != nil {
		return r.scopedAdminBindGroups(ctx, accountID, groupIDs)
	}
	existingGroupIDs, err := r.loadAccountGroupIDs(ctx, accountID)
	if err != nil {
		return err
	}
	// 使用事务保证删除旧绑定与创建新绑定的原子性
	tx, err := r.client.Tx(ctx)
	if err != nil && !errors.Is(err, dbent.ErrTxStarted) {
		return err
	}

	var txClient *dbent.Client
	if err == nil {
		defer func() { _ = tx.Rollback() }()
		txClient = tx.Client()
	} else {
		// 已处于外部事务中（ErrTxStarted），复用当前 client
		txClient = r.client
	}

	if err := lockLiveGroups(ctx, txClient, groupIDs, r.client.Driver().Dialect()); err != nil {
		return err
	}
	if _, err := txClient.AccountGroup.Delete().Where(dbaccountgroup.AccountIDEQ(accountID)).Exec(ctx); err != nil {
		return err
	}

	if len(groupIDs) == 0 {
		if tx != nil {
			return tx.Commit()
		}
		return nil
	}

	builders := make([]*dbent.AccountGroupCreate, 0, len(groupIDs))
	for i, groupID := range groupIDs {
		builders = append(builders, txClient.AccountGroup.Create().
			SetAccountID(accountID).
			SetGroupID(groupID).
			SetPriority(i+1),
		)
	}

	if _, err := txClient.AccountGroup.CreateBulk(builders...).Save(ctx); err != nil {
		return err
	}

	if tx != nil {
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	payload := buildSchedulerGroupPayload(mergeGroupIDs(existingGroupIDs, groupIDs))
	if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountGroupsChanged, &accountID, nil, payload); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue bind groups failed: account=%d err=%v", accountID, err)
	}
	return nil
}

func (r *accountRepository) ListSchedulable(ctx context.Context) ([]service.Account, error) {
	accounts, err := r.schedulableAccountsQuery(time.Now()).All(ctx)
	if err != nil {
		return nil, err
	}
	return r.accountsToService(ctx, accounts)
}

func (r *accountRepository) ListSchedulableAccountLoads(ctx context.Context) ([]service.AccountWithConcurrency, error) {
	accounts, err := r.schedulableAccountsQuery(time.Now()).
		Select(
			dbaccount.FieldID,
			dbaccount.FieldConcurrency,
			dbaccount.FieldLoadFactor,
		).
		All(ctx)
	if err != nil {
		return nil, err
	}

	loads := make([]service.AccountWithConcurrency, 0, len(accounts))
	for _, account := range accounts {
		if account.ID <= 0 {
			continue
		}
		projection := service.Account{
			ID:          account.ID,
			Concurrency: account.Concurrency,
			LoadFactor:  account.LoadFactor,
		}
		loads = append(loads, service.AccountWithConcurrency{
			ID:             account.ID,
			MaxConcurrency: projection.EffectiveLoadFactor(),
		})
	}
	return loads, nil
}

func (r *accountRepository) schedulableAccountsQuery(now time.Time) *dbent.AccountQuery {
	return r.client.Account.Query().
		Where(
			dbaccount.StatusEQ(service.StatusActive),
			dbaccount.SchedulableEQ(true),
			tempUnschedulablePredicate(),
			notExpiredPredicate(now),
			dbaccount.Or(dbaccount.OverloadUntilIsNil(), dbaccount.OverloadUntilLTE(now)),
			dbaccount.Or(dbaccount.RateLimitResetAtIsNil(), dbaccount.RateLimitResetAtLTE(now)),
		).
		Order(dbent.Asc(dbaccount.FieldPriority))
}

func (r *accountRepository) ListSchedulableByGroupID(ctx context.Context, groupID int64) ([]service.Account, error) {
	return r.queryAccountsByGroup(ctx, groupID, accountGroupQueryOptions{
		status:      service.StatusActive,
		schedulable: true,
	})
}

// schedulableCapacityByGroupIDsQuery 一次取回多个分组的可调度账号容量投影。
//
// 过滤口径与 queryAccountsByGroup(schedulable=true) 保持一致：active、schedulable、
// 未软删，以及临时不可调度、过期、过载、限流四个时间窗口。Team 工作区封禁沿用
// tempUnschedulablePredicate 的 NOT EXISTS 条件。这里按本地账号表重写，不引入上游
// 的 proxies join 与 owner_user_id 列（本地 schema 没有该列，见 V09-R62）。
const schedulableCapacityByGroupIDsQuery = `
SELECT
	ag.group_id,
	a.id AS account_id,
	a.concurrency,
	COALESCE(a.extra, '{}'::jsonb)::text AS extra
FROM account_groups ag
JOIN accounts a ON a.id = ag.account_id
WHERE ag.group_id = ANY($1)
	AND a.deleted_at IS NULL
	AND a.status = $2
	AND a.schedulable = TRUE
	AND (a.temp_unschedulable_until IS NULL OR a.temp_unschedulable_until <= $3)
	AND NOT EXISTS (
		SELECT 1 FROM openai_team_block_events AS tb
		WHERE tb.state <> 'cleared'
			AND tb.team_id = a.credentials->>'chatgpt_account_id'
	)
	AND (a.expires_at IS NULL OR a.expires_at > $3 OR a.auto_pause_on_expired = FALSE)
	AND (a.overload_until IS NULL OR a.overload_until <= $3)
	AND (a.rate_limit_reset_at IS NULL OR a.rate_limit_reset_at <= $3)
ORDER BY ag.group_id ASC, ag.priority ASC, a.priority ASC, a.id ASC`

// ListSchedulableCapacityByGroupIDs 用一次查询汇总多个分组的可调度账号容量，
// 供分组容量页替代逐分组的 ListSchedulableByGroupID。
func (r *accountRepository) ListSchedulableCapacityByGroupIDs(ctx context.Context, groupIDs []int64) ([]service.GroupAccountCapacityRow, error) {
	groupIDs = uniquePositiveInt64s(groupIDs)
	if len(groupIDs) == 0 {
		return []service.GroupAccountCapacityRow{}, nil
	}
	// 没有 SQL 执行器时退回逐分组查询，结果与批量路径一致，只是查询次数不同。
	if r.sql == nil {
		rows := make([]service.GroupAccountCapacityRow, 0)
		for _, groupID := range groupIDs {
			accounts, err := r.ListSchedulableByGroupID(ctx, groupID)
			if err != nil {
				return nil, err
			}
			for i := range accounts {
				rows = append(rows, service.GroupAccountCapacityRow{
					GroupID:     groupID,
					AccountID:   accounts[i].ID,
					Concurrency: accounts[i].Concurrency,
					Extra:       copyJSONMap(accounts[i].Extra),
				})
			}
		}
		return rows, nil
	}

	dbRows, err := r.sql.QueryContext(ctx, schedulableCapacityByGroupIDsQuery, pq.Array(groupIDs), service.StatusActive, time.Now())
	if err != nil {
		return nil, err
	}
	defer func() { _ = dbRows.Close() }()

	out := make([]service.GroupAccountCapacityRow, 0)
	for dbRows.Next() {
		var row service.GroupAccountCapacityRow
		var extraRaw string
		if err := dbRows.Scan(&row.GroupID, &row.AccountID, &row.Concurrency, &extraRaw); err != nil {
			return nil, err
		}
		if extraRaw != "" && extraRaw != "null" {
			var extra map[string]any
			if err := json.Unmarshal([]byte(extraRaw), &extra); err != nil {
				return nil, err
			}
			row.Extra = extra
		}
		out = append(out, row)
	}
	if err := dbRows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *accountRepository) ListSchedulableByPlatform(ctx context.Context, platform string) ([]service.Account, error) {
	now := time.Now()
	accounts, err := r.client.Account.Query().
		Where(
			dbaccount.PlatformEQ(platform),
			dbaccount.StatusEQ(service.StatusActive),
			dbaccount.SchedulableEQ(true),
			tempUnschedulablePredicate(),
			notExpiredPredicate(now),
			dbaccount.Or(dbaccount.OverloadUntilIsNil(), dbaccount.OverloadUntilLTE(now)),
			dbaccount.Or(dbaccount.RateLimitResetAtIsNil(), dbaccount.RateLimitResetAtLTE(now)),
		).
		Order(dbent.Asc(dbaccount.FieldPriority)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	return r.accountsToService(ctx, accounts)
}

func (r *accountRepository) ListSchedulableByGroupIDAndPlatform(ctx context.Context, groupID int64, platform string) ([]service.Account, error) {
	// 单平台查询复用多平台逻辑，保持过滤条件与排序策略一致。
	return r.queryAccountsByGroup(ctx, groupID, accountGroupQueryOptions{
		status:      service.StatusActive,
		schedulable: true,
		platforms:   []string{platform},
	})
}

func (r *accountRepository) ListSchedulableByPlatforms(ctx context.Context, platforms []string) ([]service.Account, error) {
	if len(platforms) == 0 {
		return nil, nil
	}
	// 仅返回可调度的活跃账号，并过滤处于过载/限流窗口的账号。
	// 代理与分组信息统一在 accountsToService 中批量加载，避免 N+1 查询。
	now := time.Now()
	accounts, err := r.client.Account.Query().
		Where(
			dbaccount.PlatformIn(platforms...),
			dbaccount.StatusEQ(service.StatusActive),
			dbaccount.SchedulableEQ(true),
			tempUnschedulablePredicate(),
			notExpiredPredicate(now),
			dbaccount.Or(dbaccount.OverloadUntilIsNil(), dbaccount.OverloadUntilLTE(now)),
			dbaccount.Or(dbaccount.RateLimitResetAtIsNil(), dbaccount.RateLimitResetAtLTE(now)),
		).
		Order(dbent.Asc(dbaccount.FieldPriority)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	return r.accountsToService(ctx, accounts)
}

func (r *accountRepository) ListSchedulableUngroupedByPlatform(ctx context.Context, platform string) ([]service.Account, error) {
	now := time.Now()
	accounts, err := r.client.Account.Query().
		Where(
			dbaccount.PlatformEQ(platform),
			dbaccount.StatusEQ(service.StatusActive),
			dbaccount.SchedulableEQ(true),
			dbaccount.Not(dbaccount.HasAccountGroups()),
			tempUnschedulablePredicate(),
			notExpiredPredicate(now),
			dbaccount.Or(dbaccount.OverloadUntilIsNil(), dbaccount.OverloadUntilLTE(now)),
			dbaccount.Or(dbaccount.RateLimitResetAtIsNil(), dbaccount.RateLimitResetAtLTE(now)),
		).
		Order(dbent.Asc(dbaccount.FieldPriority)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	return r.accountsToService(ctx, accounts)
}

func (r *accountRepository) ListSchedulableUngroupedByPlatforms(ctx context.Context, platforms []string) ([]service.Account, error) {
	if len(platforms) == 0 {
		return nil, nil
	}
	now := time.Now()
	accounts, err := r.client.Account.Query().
		Where(
			dbaccount.PlatformIn(platforms...),
			dbaccount.StatusEQ(service.StatusActive),
			dbaccount.SchedulableEQ(true),
			dbaccount.Not(dbaccount.HasAccountGroups()),
			tempUnschedulablePredicate(),
			notExpiredPredicate(now),
			dbaccount.Or(dbaccount.OverloadUntilIsNil(), dbaccount.OverloadUntilLTE(now)),
			dbaccount.Or(dbaccount.RateLimitResetAtIsNil(), dbaccount.RateLimitResetAtLTE(now)),
		).
		Order(dbent.Asc(dbaccount.FieldPriority)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	return r.accountsToService(ctx, accounts)
}

func (r *accountRepository) ListSchedulableByGroupIDAndPlatforms(ctx context.Context, groupID int64, platforms []string) ([]service.Account, error) {
	if len(platforms) == 0 {
		return nil, nil
	}
	// 复用按分组查询逻辑，保证分组优先级 + 账号优先级的排序与筛选一致。
	return r.queryAccountsByGroup(ctx, groupID, accountGroupQueryOptions{
		status:      service.StatusActive,
		schedulable: true,
		platforms:   platforms,
	})
}

func (r *accountRepository) SetRateLimited(ctx context.Context, id int64, resetAt time.Time) error {
	now := time.Now()
	_, err := r.client.Account.Update().
		Where(dbaccount.IDEQ(id)).
		SetRateLimitedAt(now).
		SetRateLimitResetAt(resetAt).
		Save(ctx)
	if err != nil {
		return err
	}
	if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue rate limit failed: account=%d err=%v", id, err)
	}
	r.syncSchedulerAccountSnapshot(ctx, id)
	return nil
}

// SetRateLimitedIfLater 仅在当前未限流或已有 reset 早于 resetAt 时原子延长账号级冷却，
// 防止并发旧快照或无 reset 兜底把更长冷却（如 7d）缩短。
func (r *accountRepository) SetRateLimitedIfLater(ctx context.Context, id int64, resetAt time.Time) error {
	_, err := r.execGrokCredentialCAS(ctx, id, `
		WITH updated AS (
			UPDATE accounts SET rate_limited_at = now(), rate_limit_reset_at = $2, updated_at = now()
			WHERE id = $1 AND deleted_at IS NULL
				AND (rate_limit_reset_at IS NULL OR rate_limit_reset_at < $2)
			RETURNING id
		)
		INSERT INTO scheduler_outbox (event_type, account_id, group_id, payload)
		SELECT $3, id, NULL, NULL FROM updated`, id, resetAt, service.SchedulerOutboxEventAccountChanged)
	return err
}

func (r *accountRepository) SetOllamaCloudRateLimitedIfLater(ctx context.Context, id int64, resetAt time.Time) error {
	return r.SetRateLimitedIfLater(ctx, id, resetAt)
}

func (r *accountRepository) SetModelRateLimit(ctx context.Context, id int64, scope string, resetAt time.Time) error {
	return r.setModelRateLimit(ctx, id, scope, resetAt, "", nil)
}

func (r *accountRepository) SetModelRateLimitWithReason(ctx context.Context, id int64, scope string, resetAt time.Time, reason string) error {
	return r.setModelRateLimit(ctx, id, scope, resetAt, reason, nil)
}

// SetModelRateLimitIfManageable updates extra.model_rate_limits[scope] only when
// the existing entry is absent/expired or carries a reason starting with one of
// manageablePrefixes. Used by Cline quota probes so an active unprovable reason
// (such as cline_spend_limit or cline_inference_cap) is never overwritten.
func (r *accountRepository) SetModelRateLimitIfManageable(
	ctx context.Context,
	id int64,
	scope string,
	resetAt time.Time,
	reason string,
	manageablePrefixes []string,
	now time.Time,
) (bool, error) {
	if scope == "" {
		return false, nil
	}
	nowUTC := now.UTC()
	if nowUTC.IsZero() {
		nowUTC = time.Now().UTC()
	}
	payload := map[string]string{
		"rate_limited_at":     nowUTC.Format(time.RFC3339),
		"rate_limit_reset_at": resetAt.UTC().Format(time.RFC3339),
	}
	if trimmedReason := strings.TrimSpace(reason); trimmedReason != "" {
		payload["reason"] = trimmedReason
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return false, err
	}

	client := clientFromContext(ctx, r.client)
	var updated, exists bool
	err = scanSingleRow(ctx, client, `WITH updated AS (
		UPDATE accounts SET
			extra = jsonb_set(
				jsonb_set(COALESCE(extra, '{}'::jsonb), '{model_rate_limits}'::text[], COALESCE(extra->'model_rate_limits', '{}'::jsonb), true),
				ARRAY['model_rate_limits', $1]::text[],
				$2::jsonb,
				true
			),
			updated_at = NOW()
		WHERE id = $3 AND deleted_at IS NULL
			AND (
				NOT COALESCE(jsonb_path_match_tz(
					'null'::jsonb, '$current.datetime() > $now.datetime()',
					jsonb_build_object('current', extra #> ARRAY['model_rate_limits', $1, 'rate_limit_reset_at']::text[], 'now', $4::text), true
				), false)
				OR EXISTS (
					SELECT 1 FROM unnest($5::text[]) AS p
					WHERE left(COALESCE(extra #>> ARRAY['model_rate_limits', $1, 'reason']::text[], ''), char_length(p)) = p
				)
			)
		RETURNING id
	)
	SELECT EXISTS (SELECT 1 FROM updated), EXISTS (SELECT 1 FROM accounts WHERE id = $3 AND deleted_at IS NULL)`,
		[]any{scope, raw, id, nowUTC.Format(time.RFC3339), pq.Array(manageablePrefixes)}, &updated, &exists,
	)
	if err != nil {
		return false, err
	}
	if !exists {
		return false, service.ErrAccountNotFound
	}
	if updated {
		if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
			logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue model rate limit failed: account=%d err=%v", id, err)
		}
	}
	return updated, nil
}

// ClearModelRateLimitIfMatches expires extra.model_rate_limits[scope] only when
// both stored reason and rate_limit_reset_at still match the snapshot observed by
// the recovery probe, preventing stale probes from wiping concurrent limits.
func (r *accountRepository) ClearModelRateLimitIfMatches(
	ctx context.Context,
	id int64,
	scope string,
	expectedReason string,
	expectedResetAt time.Time,
	clearAt time.Time,
) (bool, error) {
	if scope == "" {
		return false, nil
	}
	clearUTC := clearAt.UTC()
	if clearUTC.IsZero() {
		clearUTC = time.Now().UTC()
	}
	payload := map[string]string{
		"rate_limited_at":     clearUTC.Format(time.RFC3339),
		"rate_limit_reset_at": clearUTC.Format(time.RFC3339),
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return false, err
	}

	client := clientFromContext(ctx, r.client)
	var updated, exists bool
	err = scanSingleRow(ctx, client, `WITH updated AS (
		UPDATE accounts SET
			extra = jsonb_set(
				jsonb_set(COALESCE(extra, '{}'::jsonb), '{model_rate_limits}'::text[], COALESCE(extra->'model_rate_limits', '{}'::jsonb), true),
				ARRAY['model_rate_limits', $1]::text[],
				$2::jsonb,
				true
			),
			updated_at = NOW()
		WHERE id = $3 AND deleted_at IS NULL
			AND COALESCE(extra #>> ARRAY['model_rate_limits', $1, 'reason']::text[], '') = $4
			AND COALESCE(extra #>> ARRAY['model_rate_limits', $1, 'rate_limit_reset_at']::text[], '') = $5
		RETURNING id
	)
	SELECT EXISTS (SELECT 1 FROM updated), EXISTS (SELECT 1 FROM accounts WHERE id = $3 AND deleted_at IS NULL)`,
		[]any{scope, raw, id, expectedReason, expectedResetAt.UTC().Format(time.RFC3339)}, &updated, &exists,
	)
	if err != nil {
		return false, err
	}
	if !exists {
		return false, service.ErrAccountNotFound
	}
	if updated {
		if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
			logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue clear model rate limit failed: account=%d err=%v", id, err)
		}
	}
	return updated, nil
}

func (r *accountRepository) SetGrokModelRateLimitIfGeneration(ctx context.Context, id int64, scope string, resetAt time.Time, generation uint64) error {
	expected := strconv.FormatUint(generation, 10)
	return r.setModelRateLimit(ctx, id, scope, resetAt, "", &expected)
}

func (r *accountRepository) setModelRateLimit(ctx context.Context, id int64, scope string, resetAt time.Time, reason string, expectedGeneration *string) error {
	if scope == "" {
		return nil
	}
	now := time.Now().UTC()
	payload := map[string]string{
		"rate_limited_at":     now.Format(time.RFC3339),
		"rate_limit_reset_at": resetAt.UTC().Format(time.RFC3339),
	}
	if trimmedReason := strings.TrimSpace(reason); trimmedReason != "" {
		payload["reason"] = trimmedReason
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	client := clientFromContext(ctx, r.client)
	// Compare timestamps in the UPDATE predicate so a stale gateway snapshot
	// cannot shorten a Grok block. A malformed historical value is replaceable.
	var updated, exists bool
	err = scanSingleRow(ctx, client, `WITH updated AS (
		UPDATE accounts SET
			extra = jsonb_set(
				jsonb_set(COALESCE(extra, '{}'::jsonb), '{model_rate_limits}'::text[], COALESCE(extra->'model_rate_limits', '{}'::jsonb), true),
				ARRAY['model_rate_limits', $1]::text[],
				$2::jsonb,
				true
			),
			updated_at = NOW()
		WHERE id = $3 AND deleted_at IS NULL
			AND ($6::text IS NULL OR (platform = $4 AND COALESCE(extra ->> $7::text, '0') = $6))
			AND NOT COALESCE(platform = $4 AND jsonb_path_match_tz(
				'null'::jsonb, '$current.datetime() >= $next.datetime()',
				jsonb_build_object('current', extra #> ARRAY['model_rate_limits', $1, 'rate_limit_reset_at']::text[], 'next', $5::text), true
			), false)
		RETURNING id
	)
	SELECT EXISTS (SELECT 1 FROM updated), EXISTS (SELECT 1 FROM accounts WHERE id = $3 AND deleted_at IS NULL)`,
		[]any{scope, raw, id, service.PlatformGrok, payload["rate_limit_reset_at"], expectedGeneration, service.GrokModelQuotaClearGenerationExtraKey}, &updated, &exists,
	)
	if err != nil {
		return err
	}
	if !exists {
		return service.ErrAccountNotFound
	}
	if updated {
		if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
			logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue model rate limit failed: account=%d err=%v", id, err)
		}
		r.syncSchedulerAccountSnapshot(ctx, id)
	}
	return nil
}

func (r *accountRepository) SetOverloaded(ctx context.Context, id int64, until time.Time) error {
	_, err := r.client.Account.Update().
		Where(dbaccount.IDEQ(id)).
		SetOverloadUntil(until).
		Save(ctx)
	if err != nil {
		return err
	}
	if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue overload failed: account=%d err=%v", id, err)
	}
	r.syncSchedulerAccountSnapshot(ctx, id)
	return nil
}

func (r *accountRepository) SetTempUnschedulable(ctx context.Context, id int64, until time.Time, reason string) error {
	result, err := r.sql.ExecContext(ctx, `
		UPDATE accounts
		SET temp_unschedulable_until = $1,
			temp_unschedulable_reason = $2,
			updated_at = NOW()
		WHERE id = $3
			AND deleted_at IS NULL
			AND (temp_unschedulable_until IS NULL OR temp_unschedulable_until < $1)
	`, until, reason, id)
	if err != nil {
		return err
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rowsAffected == 0 {
		return nil
	}
	if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue temp unschedulable failed: account=%d err=%v", id, err)
	}
	r.syncSchedulerAccountSnapshot(ctx, id)
	return nil
}

func (r *accountRepository) ClearTempUnschedulable(ctx context.Context, id int64) error {
	if scoped := r.accountTransactionScope(ctx); scoped != r {
		return scoped.ClearTempUnschedulable(ctx, id)
	}
	_, err := r.sql.ExecContext(ctx, `
		UPDATE accounts
		SET temp_unschedulable_until = NULL,
			temp_unschedulable_reason = NULL,
			updated_at = NOW()
		WHERE id = $1
			AND deleted_at IS NULL
	`, id)
	if err != nil {
		return err
	}
	if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue clear temp unschedulable failed: account=%d err=%v", id, err)
	}
	r.syncSchedulerAccountSnapshot(ctx, id)
	return nil
}

// ClearTempUnschedulableIfMatches clears temp_unschedulable_* only when both
// temp_unschedulable_reason and temp_unschedulable_until still match the values
// observed before the probe ran, preventing stale probes from wiping newer pauses.
func (r *accountRepository) ClearTempUnschedulableIfMatches(ctx context.Context, id int64, expectedReason string, expectedUntil time.Time) (bool, error) {
	if scoped := r.accountTransactionScope(ctx); scoped != r {
		return scoped.ClearTempUnschedulableIfMatches(ctx, id, expectedReason, expectedUntil)
	}
	result, err := r.sql.ExecContext(ctx, `
		UPDATE accounts
		SET temp_unschedulable_until = NULL,
			temp_unschedulable_reason = NULL,
			updated_at = NOW()
		WHERE id = $1
			AND deleted_at IS NULL
			AND temp_unschedulable_reason = $2
			AND temp_unschedulable_until = $3
	`, id, expectedReason, expectedUntil.UTC())
	if err != nil {
		return false, err
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if rowsAffected == 0 {
		return false, nil
	}
	if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue clear temp unschedulable failed: account=%d err=%v", id, err)
	}
	return true, nil
}

func (r *accountRepository) ClearRateLimit(ctx context.Context, id int64) error {
	if scoped := r.accountTransactionScope(ctx); scoped != r {
		return scoped.ClearRateLimit(ctx, id)
	}
	_, err := r.client.Account.Update().
		Where(dbaccount.IDEQ(id)).
		ClearRateLimitedAt().
		ClearRateLimitResetAt().
		ClearOverloadUntil().
		Save(ctx)
	if err != nil {
		return err
	}
	if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue clear rate limit failed: account=%d err=%v", id, err)
	}
	r.syncSchedulerAccountSnapshot(ctx, id)
	return nil
}

// ClearRateLimitIfObserved clears only the exact Grok OAuth generation seen
// by a successful request. Mutate the row and enqueue its outbox event in one
// SQL statement, leaving a newer generation and its overload state untouched.
func (r *accountRepository) ClearRateLimitIfObserved(ctx context.Context, id int64, observedLimitedAt, observedResetAt time.Time) (bool, error) {
	if r == nil || r.sql == nil {
		return false, errors.New("account repository SQL executor is not configured")
	}
	applied, err := r.execGrokCredentialCAS(ctx, id, `
		WITH updated AS (
			UPDATE accounts AS a SET rate_limited_at = NULL, rate_limit_reset_at = NULL, updated_at = NOW()
			WHERE a.id = $1 AND a.deleted_at IS NULL AND a.platform = $2 AND a.type = $3
				AND a.rate_limited_at = $4 AND a.rate_limit_reset_at = $5
			RETURNING a.id)
		INSERT INTO scheduler_outbox (event_type, account_id, group_id, payload)
		SELECT $6, updated.id, NULL, NULL FROM updated`,
		id, service.PlatformGrok, service.AccountTypeOAuth, observedLimitedAt, observedResetAt,
		service.SchedulerOutboxEventAccountChanged)
	if err == nil && !applied {
		// A different instance may have written the newer generation.
		r.syncSchedulerAccountSnapshotDetached(ctx, id)
	}
	return applied, err
}

// UpdateGrokMediaEligibilityOverride changes only the manual override. A nil
// value removes the key entirely so that provider observations apply again.
func (r *accountRepository) UpdateGrokMediaEligibilityOverride(ctx context.Context, id int64, value *bool) (bool, error) {
	if r == nil || r.sql == nil {
		return false, errors.New("account repository SQL executor is not configured")
	}
	return r.execGrokCredentialCAS(ctx, id, `
		WITH updated AS (
			UPDATE accounts AS a SET extra = CASE WHEN $5::boolean IS NULL
				THEN COALESCE(extra, '{}'::jsonb) - $4::text
				ELSE jsonb_set(COALESCE(extra, '{}'::jsonb), ARRAY[$4::text], to_jsonb($5::boolean))
				END, updated_at = NOW()
			WHERE a.id = $1 AND a.deleted_at IS NULL AND a.platform = $2 AND a.type = $3
			RETURNING a.id)
		INSERT INTO scheduler_outbox (event_type, account_id, group_id, payload)
		SELECT $6, updated.id, NULL, NULL FROM updated`,
		id, service.PlatformGrok, service.AccountTypeOAuth, service.GrokMediaEligibleExtraKey, value,
		service.SchedulerOutboxEventAccountChanged)
}

func (r *accountRepository) ClearAntigravityQuotaScopes(ctx context.Context, id int64) error {
	if scoped := r.accountTransactionScope(ctx); scoped != r {
		return scoped.ClearAntigravityQuotaScopes(ctx, id)
	}
	client := clientFromContext(ctx, r.client)
	result, err := client.ExecContext(
		ctx,
		"UPDATE accounts SET extra = COALESCE(extra, '{}'::jsonb) - 'antigravity_quota_scopes', updated_at = NOW() WHERE id = $1 AND deleted_at IS NULL",
		id,
	)
	if err != nil {
		return err
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return service.ErrAccountNotFound
	}
	if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue clear quota scopes failed: account=%d err=%v", id, err)
	}
	return nil
}

func (r *accountRepository) ClearModelRateLimits(ctx context.Context, id int64) error {
	if scoped := r.accountTransactionScope(ctx); scoped != r {
		return scoped.ClearModelRateLimits(ctx, id)
	}
	client := clientFromContext(ctx, r.client)
	result, err := client.ExecContext(
		ctx,
		`UPDATE accounts SET extra = CASE WHEN platform = $2 THEN
			jsonb_set(COALESCE(extra, '{}'::jsonb) - 'model_rate_limits', ARRAY[$3::text],
				to_jsonb((COALESCE(extra ->> $3::text, '0')::bigint + 1)::text))
			ELSE COALESCE(extra, '{}'::jsonb) - 'model_rate_limits' END,
			updated_at = NOW() WHERE id = $1 AND deleted_at IS NULL`,
		id, service.PlatformGrok, service.GrokModelQuotaClearGenerationExtraKey,
	)
	if err != nil {
		return err
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return service.ErrAccountNotFound
	}
	if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue clear model rate limit failed: account=%d err=%v", id, err)
	}
	r.syncSchedulerAccountSnapshot(ctx, id)
	return nil
}

func (r *accountRepository) UpdateSessionWindow(ctx context.Context, id int64, start, end *time.Time, status string) error {
	builder := r.client.Account.Update().
		Where(dbaccount.IDEQ(id)).
		SetSessionWindowStatus(status)
	if start != nil {
		builder.SetSessionWindowStart(*start)
	}
	if end != nil {
		builder.SetSessionWindowEnd(*end)
	}
	_, err := builder.Save(ctx)
	if err != nil {
		return err
	}
	// 触发调度器缓存更新（仅当窗口时间有变化时）
	if start != nil || end != nil {
		if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
			logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue session window update failed: account=%d err=%v", id, err)
		}
	}
	return nil
}

// UpdateSessionWindowEnd 仅单调推进 5h 会话窗口结束时间，不动 start / status：
// 零值或已过期时间直接忽略，且仅当数据库当前为空或早于新值时更新，防止陈旧回写覆盖有效窗口。
func (r *accountRepository) UpdateSessionWindowEnd(ctx context.Context, id int64, end time.Time) error {
	if scoped := r.accountTransactionScope(ctx); scoped != r {
		return scoped.UpdateSessionWindowEnd(ctx, id, end)
	}
	if end.IsZero() || !end.After(time.Now()) {
		return nil
	}
	result, err := r.sql.ExecContext(ctx, `
		UPDATE accounts
		SET session_window_end = $1,
			updated_at = NOW()
		WHERE id = $2
			AND deleted_at IS NULL
			AND $1 > NOW()
			AND (session_window_end IS NULL OR session_window_end < $1)
	`, end, id)
	if err != nil {
		return err
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rowsAffected == 0 {
		return nil
	}
	if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue session window end update failed: account=%d err=%v", id, err)
	}
	r.syncSchedulerAccountSnapshot(ctx, id)
	return nil
}

// restoreProxyFromFallbackOriginSQL keeps the binding change, the V09-AC223
// probe-snapshot clear and the outbox row in one statement. The clear is guarded
// by account type and by the binding actually moving, so OAuth accounts and
// no-op restores keep their snapshot and every other extra key survives.
const restoreProxyFromFallbackOriginSQL = `
		WITH restored AS (
			UPDATE accounts AS a
			SET proxy_id = $1::bigint,
				proxy_fallback_origin_id = NULL,
				extra = CASE WHEN a.type = $7::text AND a.proxy_id IS DISTINCT FROM $1::bigint
					THEN COALESCE(a.extra, '{}'::jsonb) - $8::text - 'opencode_go_usage_snapshot'
					ELSE a.extra END,
				updated_at = NOW()
			WHERE a.id = $2::bigint
				AND a.deleted_at IS NULL
				AND a.proxy_fallback_origin_id = $1::bigint
				AND a.proxy_id IS NOT DISTINCT FROM $3::bigint
				AND EXISTS (
					SELECT 1 FROM proxies p
					WHERE p.id = $1::bigint
						AND p.deleted_at IS NULL
						AND p.status <> $4
						AND (p.expires_at IS NULL OR p.expires_at > $5::timestamptz)
				)
			RETURNING a.id)
		INSERT INTO scheduler_outbox (event_type, account_id, group_id, payload)
		SELECT $6, restored.id, NULL, NULL FROM restored`

// RestoreProxyFromFallbackOrigin is a compare-and-set on the account binding and
// on the origin proxy's usability. The account update, the V09-AC223 billing-probe
// snapshot clear and the account_changed outbox row commit in one statement, so a
// restore can never leave a moved account holding a stale probe snapshot.
// The snapshot is cleared only when the account is an API-Key account and the
// binding actually changes; every other extra key survives.
func (r *accountRepository) RestoreProxyFromFallbackOrigin(ctx context.Context, accountID int64, expectedProxyID *int64, originProxyID int64, now time.Time) (bool, error) {
	res, err := r.sql.ExecContext(ctx, restoreProxyFromFallbackOriginSQL,
		originProxyID, accountID, expectedProxyID, service.StatusExpired, now, service.SchedulerOutboxEventAccountChanged,
		service.AccountTypeAPIKey, service.BillingProbeSnapshotExtraKey)
	if err != nil {
		return false, fmt.Errorf("restore account %d proxy from fallback origin: %w", accountID, err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return rows > 0, nil
}

// ListAccountIDsWithFallbackOrigin returns the ids of accounts that were moved
// off originProxyID and have not been restored yet (V09-AC223).
func (r *accountRepository) ListAccountIDsWithFallbackOrigin(ctx context.Context, originProxyID int64) ([]int64, error) {
	client := clientFromContext(ctx, r.client)
	rows, err := client.QueryContext(ctx, `
		SELECT id FROM accounts
		WHERE proxy_fallback_origin_id = $1::bigint AND deleted_at IS NULL
		ORDER BY id`, originProxyID)
	if err != nil {
		return nil, fmt.Errorf("list accounts moved off proxy %d: %w", originProxyID, err)
	}
	defer func() { _ = rows.Close() }()
	ids := make([]int64, 0)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return ids, nil
}

func (r *accountRepository) SetSchedulable(ctx context.Context, id int64, schedulable bool) error {
	if scoped := r.accountTransactionScope(ctx); scoped != r {
		return scoped.SetSchedulable(ctx, id, schedulable)
	}
	_, err := r.client.Account.Update().
		Where(dbaccount.IDEQ(id)).
		SetSchedulable(schedulable).
		Save(ctx)
	if err != nil {
		return err
	}
	if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue schedulable change failed: account=%d err=%v", id, err)
	}
	if !schedulable {
		r.syncSchedulerAccountSnapshot(ctx, id)
	}
	return nil
}

func (r *accountRepository) AutoPauseExpiredAccounts(ctx context.Context, now time.Time) (int64, error) {
	rows, err := r.sql.QueryContext(ctx, `
		UPDATE accounts
		SET schedulable = FALSE,
			updated_at = NOW()
		WHERE deleted_at IS NULL
			AND schedulable = TRUE
			AND auto_pause_on_expired = TRUE
			AND expires_at IS NOT NULL
			AND expires_at <= $1
		RETURNING id
	`, now)
	if err != nil {
		return 0, err
	}
	defer func() {
		_ = rows.Close()
	}()

	accountIDs := make([]int64, 0)
	for rows.Next() {
		var accountID int64
		if err := rows.Scan(&accountID); err != nil {
			return 0, err
		}
		accountIDs = append(accountIDs, accountID)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}

	if len(accountIDs) > 0 {
		// 只刷新本次暂停的账号及其所属分组，避免少量账号到期触发所有调度桶重建。
		payload := map[string]any{"account_ids": accountIDs}
		if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountBulkChanged, nil, nil, payload); err != nil {
			logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue auto pause account changes failed: err=%v", err)
		}
	}
	return int64(len(accountIDs)), nil
}

func (r *accountRepository) UpdateExtra(ctx context.Context, id int64, updates map[string]any) error {
	if scoped := r.accountTransactionScope(ctx); scoped != r {
		return scoped.UpdateExtra(ctx, id, updates)
	}
	updates = stripOpenCodeGoManagedExtra(mergeManagedCatalogExtra(updates, nil))
	updates = stripCodexFingerprintSeedFromExtraUpdate(updates)
	if len(updates) == 0 {
		return nil
	}

	// 使用 JSONB 合并操作实现原子更新，避免读-改-写的并发丢失更新问题
	// 同时确保指纹种子存在（若不存在则初始化）
	payload, err := json.Marshal(updates)
	if err != nil {
		return err
	}

	client := clientFromContext(ctx, r.client)
	result, err := client.ExecContext(
		ctx,
		"UPDATE accounts SET extra = COALESCE(extra, '{}'::jsonb) || "+ensureCodexFingerprintSeedSQL()+" || $1::jsonb, updated_at = NOW() WHERE id = $2 AND deleted_at IS NULL",
		string(payload), id,
	)

	if err != nil {
		return err
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return service.ErrAccountNotFound
	}
	if shouldEnqueueSchedulerOutboxForExtraUpdates(updates) {
		if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
			logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue extra update failed: account=%d err=%v", id, err)
		}
	} else {
		// 观测型 extra 字段不需要触发 bucket 重建，但仍同步单账号快照，
		// 让 sticky session / GetAccount 命中缓存时也能读到最新数据，
		// 同时避免缓存局部 patch 覆盖掉并发写入的其它账号字段。
		r.syncSchedulerAccountSnapshot(ctx, id)
	}
	return nil
}

func shouldEnqueueSchedulerOutboxForExtraUpdates(updates map[string]any) bool {
	if len(updates) == 0 {
		return false
	}
	for key := range updates {
		if isSchedulerNeutralExtraKey(key) {
			continue
		}
		return true
	}
	return false
}

func isSchedulerNeutralExtraKey(key string) bool {
	key = strings.TrimSpace(key)
	_, ok := schedulerNeutralExtraKeys[key]
	return ok || isCodexQuotaExtraKey(key) || strings.HasPrefix(key, "passive_usage_")
}

func isCodexQuotaExtraKey(key string) bool {
	if key == codexQuotaUpdatedAtKey {
		return true
	}
	for _, prefix := range codexQuotaExtraPrefixes {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

// stripCodexFingerprintSeedFromExtraUpdate removes the seed key from updates
// to prevent manual injection; seeds are managed by ensureCodexFingerprintSeedSQL
func stripCodexFingerprintSeedFromExtraUpdate(updates map[string]any) map[string]any {
	delete(updates, "codex_fingerprint_seed")
	return updates
}

// stripCodexFingerprintSeedFromBulkExtra returns a copy of extra without the
// caller-supplied seed key. Bulk updates share the same ensure fragment as
// UpdateExtra, so a hand-written seed merged before it would be preserved by
// the COALESCE branch and bypass the system-managed seed. The caller's map is
// deliberately left untouched: an in-place delete would be a surprising side
// effect on request-owned data.
func stripCodexFingerprintSeedFromBulkExtra(extra map[string]any) map[string]any {
	if extra == nil {
		return nil
	}
	if _, ok := extra["codex_fingerprint_seed"]; !ok {
		return extra
	}
	stripped := maps.Clone(extra)
	if stripped == nil {
		stripped = make(map[string]any, len(extra))
		for key, value := range extra {
			stripped[key] = value
		}
	}
	delete(stripped, "codex_fingerprint_seed")
	return stripped
}

// ensureCodexFingerprintSeedSQL returns a SQL fragment that ensures the seed exists,
// generating a new UUID if needed. Used in UPDATE statements with JSONB merge.
func ensureCodexFingerprintSeedSQL() string {
	return "jsonb_build_object('codex_fingerprint_seed', COALESCE((extra->'codex_fingerprint_seed'), to_jsonb(gen_random_uuid()::text)))"
}

// mergeAccountExtraForUpdate protects observations when a full account edit
// echoes stale Extra. current must come from the row locked for the update.
// Incremental observation writes via UpdateExtra do not use this merge.
func mergeAccountExtraForUpdate(incoming, current map[string]any) map[string]any {
	incoming = mergeManagedCatalogExtra(incoming, current)
	var extra map[string]any
	// A second edit may have read the previous window before the first edit
	// reset it. Recheck under FOR UPDATE so it cannot erase intervening usage.
	config := service.Account{Extra: incoming}
	if config.HasFixedQuotaWindow() {
		extra = maps.Clone(incoming)
		if used, ok := current["quota_used"]; ok {
			extra["quota_used"] = used
		}
		service.NormalizeFixedQuotaWindows(extra, current, time.Now())
	}
	for key := range incoming {
		if isCodexQuotaExtraKey(key) {
			if extra == nil {
				extra = maps.Clone(incoming)
			}
			delete(extra, key)
		}
	}
	for key, value := range current {
		if isCodexQuotaExtraKey(key) {
			if extra == nil {
				extra = maps.Clone(incoming)
				if extra == nil {
					extra = make(map[string]any, 1)
				}
			}
			extra[key] = value
		}
	}
	if extra != nil {
		return extra
	}
	return incoming
}

func stripOpenCodeGoManagedExtra(incoming map[string]any) map[string]any {
	if incoming == nil {
		return nil
	}
	_, hasAuto := incoming[service.OpenCodeGoUsageAutoRefreshExtraKey]
	_, hasSnapshot := incoming[service.OpenCodeGoUsageSnapshotExtraKey]
	if !hasAuto && !hasSnapshot {
		return incoming
	}
	extra := maps.Clone(incoming)
	delete(extra, service.OpenCodeGoUsageAutoRefreshExtraKey)
	delete(extra, service.OpenCodeGoUsageSnapshotExtraKey)
	return extra
}

// mergeOpenCodeGoManagedExtraForUpdate enforces the OpenCode Go managed usage
// state matrix under the UPDATE row lock:
//   - client-supplied managed keys are always stripped first;
//   - when group identity is unchanged and the updated row remains eligible,
//     auto_refresh is backfilled from the locked DB row, and snapshot is
//     backfilled iff proxy_id is also unchanged;
//   - when group identity changes or eligibility is lost, both keys are cleared.
func mergeOpenCodeGoManagedExtraForUpdate(account *service.Account, current *dbent.Account, merged map[string]any) map[string]any {
	extra := stripOpenCodeGoManagedExtra(merged)
	if account == nil || current == nil || !service.IsOpenCodeGoUsageAccount(account) {
		return extra
	}
	oldAccount := &service.Account{
		Platform:    current.Platform,
		Type:        current.Type,
		Credentials: current.Credentials,
		ProxyID:     current.ProxyID,
	}
	if !service.OpenCodeGoUsageGroupIdentityEqual(oldAccount, account) {
		return extra
	}
	autoVal, hasAuto := current.Extra[service.OpenCodeGoUsageAutoRefreshExtraKey]
	proxyUnchanged := (current.ProxyID == nil && account.ProxyID == nil) ||
		(current.ProxyID != nil && account.ProxyID != nil && *current.ProxyID == *account.ProxyID)
	snapVal, hasSnap := current.Extra[service.OpenCodeGoUsageSnapshotExtraKey]
	if !hasAuto && (!proxyUnchanged || !hasSnap) {
		return extra
	}
	out := maps.Clone(extra)
	if out == nil {
		out = make(map[string]any, 2)
	}
	if hasAuto {
		out[service.OpenCodeGoUsageAutoRefreshExtraKey] = autoVal
	}
	if proxyUnchanged && hasSnap {
		out[service.OpenCodeGoUsageSnapshotExtraKey] = snapVal
	}
	return out
}

func buildAccountBulkUpdateSQL(ids []int64, updates service.AccountBulkUpdate) (string, []any, bool, error) {
	if len(ids) == 0 {
		return "", nil, false, nil
	}

	setClauses := make([]string, 0, 8)
	args := make([]any, 0, 8)

	idx := 1
	if updates.Name != nil {
		setClauses = append(setClauses, "name = $"+itoa(idx))
		args = append(args, *updates.Name)
		idx++
	}
	proxyChangedExpr := ""
	if updates.ProxyID != nil {
		// 0 表示清除代理（前端发送 0 而不是 null 来表达清除意图）
		if *updates.ProxyID == 0 {
			setClauses = append(setClauses, "proxy_id = NULL")
			proxyChangedExpr = "proxy_id IS NOT NULL"
		} else {
			proxyPlaceholder := "$" + itoa(idx)
			setClauses = append(setClauses, "proxy_id = "+proxyPlaceholder)
			proxyChangedExpr = "proxy_id IS DISTINCT FROM " + proxyPlaceholder + "::bigint"
			args = append(args, *updates.ProxyID)
			idx++
		}
	}
	if updates.Concurrency != nil {
		setClauses = append(setClauses, "concurrency = $"+itoa(idx))
		args = append(args, *updates.Concurrency)
		idx++
	}
	if updates.Priority != nil {
		setClauses = append(setClauses, "priority = $"+itoa(idx))
		args = append(args, *updates.Priority)
		idx++
	}
	if updates.RateMultiplier != nil {
		setClauses = append(setClauses, "rate_multiplier = $"+itoa(idx))
		args = append(args, *updates.RateMultiplier)
		idx++
	}
	if updates.LoadFactor != nil {
		if *updates.LoadFactor <= 0 {
			setClauses = append(setClauses, "load_factor = NULL")
		} else {
			setClauses = append(setClauses, "load_factor = $"+itoa(idx))
			args = append(args, *updates.LoadFactor)
			idx++
		}
	}
	if updates.Status != nil {
		setClauses = append(setClauses, "status = $"+itoa(idx))
		args = append(args, *updates.Status)
		idx++
	}
	if updates.Schedulable != nil {
		setClauses = append(setClauses, "schedulable = $"+itoa(idx))
		args = append(args, *updates.Schedulable)
		idx++
	}
	// JSONB 需要合并而非覆盖，使用 raw SQL 保持旧行为。
	credentialPlaceholder := ""
	credentials := service.SanitizeStoredCredentials(updates.Credentials)
	if len(credentials) > 0 {
		payload, err := json.Marshal(credentials)
		if err != nil {
			return "", nil, false, err
		}
		credentialPlaceholder = "$" + itoa(idx)
		setClauses = append(setClauses, "credentials = COALESCE(credentials, '{}'::jsonb) || "+credentialPlaceholder+"::jsonb")
		args = append(args, payload)
		idx++
	}
	// OpenCode Go 身份清理：组身份（api_key / 挂载平台 base_url / opencode_go
	// account_mode 转 zen）变更时清除开关与快照；仅代理变更时清除快照保留开关。
	opencodeOldBaseURL := opencodeGoBaseURLMatchSQLPrefix + "credentials ->> 'base_url'" + opencodeGoBaseURLMatchSQLSuffix
	opencodeOldUsageIdentity := "((platform = 'opencode_go' AND COALESCE(btrim(credentials ->> 'account_mode') <> 'zen', true))" +
		" OR (platform IN (" + opencodeGoUsageMountPlatformsSQL + ") AND " + opencodeOldBaseURL + "))"
	opencodeEligibleAccount := "type = 'apikey' AND " + opencodeOldUsageIdentity
	opencodeGroupIdentityChanges := make([]string, 0, 3)
	if credentialPlaceholder != "" {
		if _, ok := credentials["api_key"]; ok {
			opencodeGroupIdentityChanges = append(opencodeGroupIdentityChanges,
				opencodeOldUsageIdentity+" AND credentials -> 'api_key' IS DISTINCT FROM "+credentialPlaceholder+"::jsonb -> 'api_key'")
		}
		if _, ok := credentials["base_url"]; ok {
			opencodeGroupIdentityChanges = append(opencodeGroupIdentityChanges,
				"platform IN ("+opencodeGoUsageMountPlatformsSQL+") AND "+opencodeOldBaseURL+
					" AND ("+opencodeGoBaseURLMatchSQLPrefix+credentialPlaceholder+"::jsonb ->> 'base_url'"+opencodeGoBaseURLMatchSQLSuffix+") IS NOT TRUE")
		}
		if _, ok := credentials["account_mode"]; ok {
			opencodeGroupIdentityChanges = append(opencodeGroupIdentityChanges,
				"platform = 'opencode_go' AND COALESCE(btrim(credentials ->> 'account_mode') <> 'zen', true)"+
					" AND COALESCE(btrim("+credentialPlaceholder+"::jsonb ->> 'account_mode') <> 'zen', true) IS NOT TRUE")
		}
	}
	opencodeGroupIdentityChanged := ""
	if len(opencodeGroupIdentityChanges) > 0 {
		opencodeGroupIdentityChanged = "(" + opencodeEligibleAccount + " AND (" + joinClauses(opencodeGroupIdentityChanges, " OR ") + "))"
	}
	opencodeSnapshotIdentityChanged := ""
	if proxyChangedExpr != "" {
		opencodeSnapshotIdentityChanged = "(" + opencodeEligibleAccount + " AND " + proxyChangedExpr + ")"
	}
	// extra 只允许一条赋值：PostgreSQL 对同一列重复赋值会报
	// "multiple assignments to same column"。调用方 extra、受管清理与指纹种子
	// 同时存在时合并成一个 JSONB 表达式。
	extra := stripOpenCodeGoManagedExtra(mergeManagedCatalogExtra(stripCodexFingerprintSeedFromBulkExtra(updates.Extra), nil))
	if len(extra) > 0 || opencodeGroupIdentityChanged != "" || opencodeSnapshotIdentityChanged != "" || updates.EnsureCodexFingerprintSeed {
		baseExtra := "COALESCE(extra, '{}'::jsonb)"
		elseExtra := "extra"
		if len(extra) > 0 {
			payload, err := json.Marshal(extra)
			if err != nil {
				return "", nil, false, err
			}
			baseExtra = "COALESCE(extra, '{}'::jsonb) || $" + itoa(idx) + "::jsonb"
			elseExtra = baseExtra
			args = append(args, payload)
			idx++
		}
		extraExpr := baseExtra
		caseBranches := make([]string, 0, 2)
		if opencodeGroupIdentityChanged != "" {
			caseBranches = append(caseBranches,
				" WHEN "+opencodeGroupIdentityChanged+" THEN ("+baseExtra+") - 'opencode_go_usage_auto_refresh' - 'opencode_go_usage_snapshot'")
		}
		if opencodeSnapshotIdentityChanged != "" {
			caseBranches = append(caseBranches,
				" WHEN "+opencodeSnapshotIdentityChanged+" THEN ("+baseExtra+") - 'opencode_go_usage_snapshot'")
		}
		if len(caseBranches) > 0 {
			extraExpr = "CASE" + strings.Join(caseBranches, "") + " ELSE " + elseExtra + " END"
		}
		if updates.EnsureCodexFingerprintSeed {
			// 使用 || 操作确保种子无条件存在
			ensure := ensureCodexFingerprintSeedSQL()
			if len(caseBranches) > 0 && len(extra) == 0 {
				extraExpr = "COALESCE(" + extraExpr + ", '{}'::jsonb) || " + ensure
			} else {
				extraExpr += " || " + ensure
			}
		}
		setClauses = append(setClauses, "extra = "+extraExpr)
	}

	if len(setClauses) == 0 {
		return "", nil, false, nil
	}

	setClauses = append(setClauses, "updated_at = NOW()")

	query := "UPDATE accounts SET " + joinClauses(setClauses, ", ") + " WHERE id = ANY($" + itoa(idx) + ") AND deleted_at IS NULL"
	args = append(args, pq.Array(ids))
	return query, args, true, nil
}

func (r *accountRepository) BulkUpdate(ctx context.Context, ids []int64, updates service.AccountBulkUpdate) (int64, error) {
	query, args, hasUpdates, err := buildAccountBulkUpdateSQL(ids, updates)
	if err != nil || !hasUpdates {
		return 0, err
	}
	result, err := r.sql.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	if rows > 0 {
		payload := map[string]any{"account_ids": ids}
		if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountBulkChanged, nil, nil, payload); err != nil {
			logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue bulk update failed: err=%v", err)
		}
		shouldSync := false
		if updates.Status != nil && (*updates.Status == service.StatusError || *updates.Status == service.StatusDisabled) {
			shouldSync = true
		}
		if updates.Schedulable != nil && !*updates.Schedulable {
			shouldSync = true
		}
		if shouldSync {
			r.syncSchedulerAccountSnapshots(ctx, ids)
		}
	}
	return rows, nil
}

// BulkUpdateWithGroups applies account fields and optional group bindings in
// one SQL transaction. Missing/deleted targets and platform/type-specific
// field mismatches are rejected as one 422 batch; no partial success is
// returned.
func (r *accountRepository) BulkUpdateWithGroups(ctx context.Context, ids []int64, updates service.AccountBulkUpdate, groupIDs []int64) ([]int64, error) {
	return r.bulkUpdateWithGroupsValidated(ctx, ids, updates, groupIDs, nil, false)
}

func (r *accountRepository) BulkUpdateWithGroupsValidated(ctx context.Context, ids []int64, updates service.AccountBulkUpdate, groupIDs []int64, expectedTargets []service.AccountBulkUpdateTarget, checkMixedChannel bool) ([]int64, error) {
	return r.bulkUpdateWithGroupsValidated(ctx, ids, updates, groupIDs, expectedTargets, checkMixedChannel)
}

func (r *accountRepository) bulkUpdateWithGroupsValidated(ctx context.Context, ids []int64, updates service.AccountBulkUpdate, groupIDs []int64, expectedTargets []service.AccountBulkUpdateTarget, checkMixedChannel bool) ([]int64, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	ids = uniqueInt64s(ids)
	if r.db == nil {
		return nil, fmt.Errorf("bulk update atomic transaction requires *sql.DB")
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, "SELECT id, platform, type, credentials, extra, parent_account_id FROM accounts WHERE id = ANY($1) AND deleted_at IS NULL FOR UPDATE", pq.Array(ids))
	if err != nil {
		return nil, err
	}
	lockedIDs := make([]int64, 0, len(ids))
	lockedTargets := make([]service.AccountBulkUpdateTarget, 0, len(ids))
	lockedConfigs := make(map[int64]lockedBulkAccountConfig, len(ids))
	for rows.Next() {
		var target service.AccountBulkUpdateTarget
		var credentialsJSON, extraJSON []byte
		var parentAccountID sql.NullInt64
		if err := rows.Scan(&target.ID, &target.Platform, &target.Type, &credentialsJSON, &extraJSON, &parentAccountID); err != nil {
			_ = rows.Close()
			return nil, err
		}
		credentials, err := decodeBulkAccountJSON(credentialsJSON)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		extra, err := decodeBulkAccountJSON(extraJSON)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		lockedIDs = append(lockedIDs, target.ID)
		lockedTargets = append(lockedTargets, target)
		lockedConfigs[target.ID] = lockedBulkAccountConfig{Credentials: credentials, Extra: extra, ParentAccountID: parentAccountID}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if len(lockedIDs) != len(ids) {
		return nil, service.ErrBulkUpdateTargetInvalid
	}
	clearForcedResponsesIDs, err := validateLockedOpenAIBulkConfig(lockedTargets, lockedConfigs, updates)
	if err != nil {
		return nil, err
	}
	if err := validateLockedBulkUpdateTargets(lockedTargets, updates, expectedTargets); err != nil {
		return nil, err
	}
	if checkMixedChannel {
		if err := validateMixedChannelTargets(ctx, tx, lockedTargets, groupIDs); err != nil {
			return nil, err
		}
	}
	lockedByID := make(map[int64]service.AccountBulkUpdateTarget, len(lockedTargets))
	for _, target := range lockedTargets {
		lockedByID[target.ID] = target
	}
	orderedTargets := make([]service.AccountBulkUpdateTarget, 0, len(ids))
	for _, id := range ids {
		target, ok := lockedByID[id]
		if !ok {
			return nil, service.ErrBulkUpdateTargetInvalid
		}
		orderedTargets = append(orderedTargets, target)
	}
	lockedTargets = orderedTargets
	lockedIDs = make([]int64, 0, len(lockedTargets))
	for _, target := range lockedTargets {
		lockedIDs = append(lockedIDs, target.ID)
	}

	accountUpdates := updates
	if _, hasLongContextPatch := updates.Extra["openai_long_context_billing_enabled"]; hasLongContextPatch {
		accountUpdates.Extra = make(map[string]any, len(updates.Extra)-1)
		for key, value := range updates.Extra {
			if key != "openai_long_context_billing_enabled" {
				accountUpdates.Extra[key] = value
			}
		}
	}
	if query, args, hasUpdates, err := buildAccountBulkUpdateSQL(lockedIDs, accountUpdates); err != nil {
		return nil, err
	} else if hasUpdates {
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return nil, err
		}
	}
	if _, hasLongContextPatch := updates.Extra["openai_long_context_billing_enabled"]; hasLongContextPatch {
		parentIDs := make([]int64, 0, len(lockedTargets))
		for _, target := range lockedTargets {
			if !lockedConfigs[target.ID].ParentAccountID.Valid {
				parentIDs = append(parentIDs, target.ID)
			}
		}
		patch, err := json.Marshal(map[string]any{
			"openai_long_context_billing_enabled": updates.Extra["openai_long_context_billing_enabled"],
		})
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE accounts SET extra = COALESCE(extra, '{}'::jsonb) || $1::jsonb, updated_at = NOW() WHERE id = ANY($2) AND deleted_at IS NULL",
			string(patch), pq.Array(parentIDs),
		); err != nil {
			return nil, err
		}
	}
	if len(clearForcedResponsesIDs) > 0 {
		if _, err := tx.ExecContext(ctx,
			"UPDATE accounts SET extra = COALESCE(extra, '{}'::jsonb) || '{\"openai_responses_mode\":\"auto\"}'::jsonb, updated_at = NOW() WHERE id = ANY($1) AND deleted_at IS NULL",
			pq.Array(clearForcedResponsesIDs),
		); err != nil {
			return nil, err
		}
	}

	if groupIDs != nil {
		if err := lockLiveGroups(ctx, tx, groupIDs, r.client.Driver().Dialect()); err != nil {
			return nil, err
		}
		previousGroupIDs, err := loadAccountGroupIDsForUpdate(ctx, tx, lockedIDs)
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM account_groups WHERE account_id = ANY($1)", pq.Array(lockedIDs)); err != nil {
			return nil, err
		}
		for _, accountID := range lockedIDs {
			for priority, groupID := range groupIDs {
				if _, err := tx.ExecContext(ctx,
					"INSERT INTO account_groups (account_id, group_id, priority) VALUES ($1, $2, $3)",
					accountID, groupID, priority+1,
				); err != nil {
					return nil, err
				}
			}
			changedGroupIDs := mergeGroupIDs(previousGroupIDs[accountID], groupIDs)
			if err := enqueueSchedulerOutbox(ctx, tx, service.SchedulerOutboxEventAccountGroupsChanged, &accountID, nil, buildSchedulerGroupPayload(changedGroupIDs)); err != nil {
				return nil, err
			}
		}
	}

	if err := enqueueSchedulerOutbox(ctx, tx, service.SchedulerOutboxEventAccountBulkChanged, nil, nil, map[string]any{"account_ids": lockedIDs}); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}

	if (updates.Status != nil && (*updates.Status == service.StatusError || *updates.Status == service.StatusDisabled)) ||
		(updates.Schedulable != nil && !*updates.Schedulable) {
		r.syncSchedulerAccountSnapshots(ctx, lockedIDs)
	}
	return lockedIDs, nil
}

type lockedBulkAccountConfig struct {
	Credentials     map[string]any
	Extra           map[string]any
	ParentAccountID sql.NullInt64
}

func decodeBulkAccountJSON(raw []byte) (map[string]any, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var values map[string]any
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, err
	}
	return values, nil
}

func validateLockedOpenAIBulkConfig(
	targets []service.AccountBulkUpdateTarget,
	configs map[int64]lockedBulkAccountConfig,
	updates service.AccountBulkUpdate,
) ([]int64, error) {
	_, hasCapabilitiesPatch := updates.Credentials["openai_capabilities"]
	_, hasResponsesModePatch := updates.Extra["openai_responses_mode"]
	longContextValue, hasLongContextPatch := updates.Extra["openai_long_context_billing_enabled"]
	if !hasCapabilitiesPatch && !hasResponsesModePatch && !hasLongContextPatch {
		return nil, nil
	}
	if hasLongContextPatch {
		if _, ok := longContextValue.(bool); !ok {
			return nil, service.ErrBulkOpenAILongContextInvalid
		}
	}
	targetsByID := make(map[int64]service.AccountBulkUpdateTarget, len(targets))
	for _, target := range targets {
		targetsByID[target.ID] = target
	}

	clearForcedIDs := make([]int64, 0)
	for _, target := range targets {
		config := configs[target.ID]
		if hasLongContextPatch {
			if config.ParentAccountID.Valid {
				parent, selected := targetsByID[config.ParentAccountID.Int64]
				parentConfig := configs[config.ParentAccountID.Int64]
				if !selected || parentConfig.ParentAccountID.Valid || parent.Platform != service.PlatformOpenAI || parent.Type != service.AccountTypeOAuth {
					return nil, service.ErrBulkOpenAIShadowParentRequired
				}
			} else if target.Platform != service.PlatformOpenAI || target.Type != service.AccountTypeOAuth {
				return nil, service.ErrBulkOpenAILongContextInvalid
			}
		}
		if hasCapabilitiesPatch && target.Platform != service.PlatformOpenAI {
			return nil, service.ErrBulkOpenAICapabilitiesInvalid
		}
		if hasResponsesModePatch && (target.Platform != service.PlatformOpenAI || target.Type != service.AccountTypeAPIKey) {
			return nil, service.ErrBulkOpenAIResponsesModeInvalid
		}
		if target.Platform != service.PlatformOpenAI {
			continue
		}

		credentials := mergeBulkJSON(config.Credentials, updates.Credentials)
		capabilityValue, capabilityConfigured := credentials["openai_capabilities"]
		hasChat := true
		if capabilityConfigured {
			var err error
			hasChat, err = bulkCapabilitiesIncludeChat(capabilityValue)
			if err != nil {
				return nil, service.ErrBulkOpenAICapabilitiesInvalid
			}
		}

		extra := mergeBulkJSON(config.Extra, updates.Extra)
		mode := "auto"
		if rawMode, ok := extra["openai_responses_mode"]; ok {
			value, valid := rawMode.(string)
			if !valid {
				return nil, service.ErrBulkOpenAIResponsesModeInvalid
			}
			mode = strings.TrimSpace(value)
		}
		if mode != "auto" && mode != "force_responses" && mode != "force_chat_completions" {
			return nil, service.ErrBulkOpenAIResponsesModeInvalid
		}
		if target.Type != service.AccountTypeAPIKey && mode != "auto" {
			return nil, service.ErrBulkOpenAIResponsesModeInvalid
		}

		if hasResponsesModePatch && mode == "force_responses" && !hasChat {
			return nil, service.ErrBulkOpenAIResponsesRequiresChat
		}
		if hasCapabilitiesPatch && !hasResponsesModePatch && strings.HasPrefix(mode, "force_") && !hasChat {
			clearForcedIDs = append(clearForcedIDs, target.ID)
		}
	}
	return clearForcedIDs, nil
}

func mergeBulkJSON(existing, patch map[string]any) map[string]any {
	merged := make(map[string]any, len(existing)+len(patch))
	for key, value := range existing {
		merged[key] = value
	}
	for key, value := range patch {
		merged[key] = value
	}
	return merged
}

func bulkCapabilitiesIncludeChat(raw any) (bool, error) {
	normalize := func(value string) string {
		return strings.ToLower(strings.TrimSpace(value))
	}
	allowed := func(value string) bool {
		value = normalize(value)
		return value == "chat_completions" || value == "embeddings"
	}
	hasChat := false
	switch values := raw.(type) {
	case nil:
		return true, nil
	case []any:
		if len(values) == 0 {
			return true, nil
		}
		for _, item := range values {
			value, ok := item.(string)
			if !ok || !allowed(value) {
				return false, errors.New("unsupported OpenAI capability")
			}
			hasChat = hasChat || normalize(value) == "chat_completions"
		}
	case []string:
		if len(values) == 0 {
			return true, nil
		}
		for _, value := range values {
			if !allowed(value) {
				return false, errors.New("unsupported OpenAI capability")
			}
			hasChat = hasChat || normalize(value) == "chat_completions"
		}
	case map[string]any:
		if len(values) == 0 {
			return true, nil
		}
		for key, enabled := range values {
			if !allowed(key) {
				return false, errors.New("unsupported OpenAI capability")
			}
			flag, ok := enabled.(bool)
			if !ok {
				return false, errors.New("invalid OpenAI capability flag")
			}
			hasChat = hasChat || normalize(key) == "chat_completions" && flag
		}
	case map[string]bool:
		if len(values) == 0 {
			return true, nil
		}
		for key, enabled := range values {
			if !allowed(key) {
				return false, errors.New("unsupported OpenAI capability")
			}
			hasChat = hasChat || key == "chat_completions" && enabled
		}
	default:
		return false, errors.New("invalid OpenAI capabilities")
	}
	return hasChat, nil
}

func uniqueInt64s(ids []int64) []int64 {
	seen := make(map[int64]struct{}, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

// uniquePositiveInt64s 去重并丢弃非正数，容量批量查询的分组 ID 不允许 0 或负数。
func uniquePositiveInt64s(ids []int64) []int64 {
	seen := make(map[int64]struct{}, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

func validateBulkUpdateTargets(accounts []*service.Account, updates service.AccountBulkUpdate, expected []service.AccountBulkUpdateTarget) error { //nolint:unused // local-fork helper retained from earlier upstream syncs; re-wiring is out of scope for the lint fix
	targets := make([]service.AccountBulkUpdateTarget, 0, len(accounts))
	for _, account := range accounts {
		if account != nil {
			targets = append(targets, service.AccountBulkUpdateTarget{ID: account.ID, Platform: account.Platform, Type: account.Type})
		}
	}
	return validateLockedBulkUpdateTargets(targets, updates, expected)
}

func validateLockedBulkUpdateTargets(targets []service.AccountBulkUpdateTarget, updates service.AccountBulkUpdate, expected []service.AccountBulkUpdateTarget) error {
	expectedByID := make(map[int64]service.AccountBulkUpdateTarget, len(expected))
	for _, target := range expected {
		expectedByID[target.ID] = target
	}
	for _, target := range targets {
		if expected, ok := expectedByID[target.ID]; ok && (expected.Platform != target.Platform || expected.Type != target.Type) {
			return service.ErrBulkUpdateTargetInvalid
		}
		if !bulkUpdateFieldApplicable(target.Platform, target.Type, updates) {
			return service.ErrBulkUpdateFieldNotApplicable
		}
	}
	return nil
}

func bulkUpdateFieldApplicable(platform, accountType string, updates service.AccountBulkUpdate) bool {
	if !platformSpecificBulkFieldsPresent(updates) {
		return true
	}
	isOpenAI := platform == service.PlatformOpenAI
	isOAuth := isOpenAI && accountType == service.AccountTypeOAuth
	isAPIKey := isOpenAI && accountType == service.AccountTypeAPIKey
	if hasAnyKey(updates.Extra, "openai_compact_mode") || hasAnyKey(updates.Credentials, "compact_model_mapping") {
		if !isOAuth && !isAPIKey {
			return false
		}
	}
	if hasAnyKey(updates.Extra, "openai_oauth_responses_websockets_v2_mode", "openai_oauth_responses_websockets_v2_enabled", "codex_fingerprint_mode") && !isOAuth {
		return false
	}
	if hasAnyKey(updates.Extra, "openai_apikey_responses_websockets_v2_mode", "openai_apikey_responses_websockets_v2_enabled", "structured_output_mode") && !isAPIKey {
		return false
	}
	return true
}

func platformSpecificBulkFieldsPresent(updates service.AccountBulkUpdate) bool {
	return hasAnyKey(updates.Extra,
		"openai_compact_mode", "openai_oauth_responses_websockets_v2_mode", "openai_oauth_responses_websockets_v2_enabled",
		"openai_apikey_responses_websockets_v2_mode", "openai_apikey_responses_websockets_v2_enabled", "codex_fingerprint_mode", "structured_output_mode") ||
		hasAnyKey(updates.Credentials, "compact_model_mapping")
}

func hasAnyKey(values map[string]any, keys ...string) bool {
	for _, key := range keys {
		if _, ok := values[key]; ok {
			return true
		}
	}
	return false
}

func loadAccountGroupIDsForUpdate(ctx context.Context, tx *sql.Tx, accountIDs []int64) (map[int64][]int64, error) {
	result := make(map[int64][]int64, len(accountIDs))
	for _, accountID := range accountIDs {
		result[accountID] = nil
	}
	rows, err := tx.QueryContext(ctx, "SELECT account_id, group_id FROM account_groups WHERE account_id = ANY($1) FOR UPDATE", pq.Array(accountIDs))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var accountID, groupID int64
		if err := rows.Scan(&accountID, &groupID); err != nil {
			return nil, err
		}
		result[accountID] = append(result[accountID], groupID)
	}
	return result, rows.Err()
}

func validateMixedChannelTargets(ctx context.Context, tx *sql.Tx, targets []service.AccountBulkUpdateTarget, groupIDs []int64) error {
	if tx == nil || len(groupIDs) == 0 {
		return nil
	}
	groupIDs = uniqueInt64s(groupIDs)
	if _, err := tx.ExecContext(ctx, "SELECT id FROM groups WHERE id = ANY($1) FOR UPDATE", pq.Array(groupIDs)); err != nil {
		return err
	}

	var antigravityTarget, anthropicTarget *service.AccountBulkUpdateTarget
	targetIDs := make([]int64, 0, len(targets))
	for i := range targets {
		target := &targets[i]
		targetIDs = append(targetIDs, target.ID)
		switch target.Platform {
		case service.PlatformAntigravity:
			antigravityTarget = target
		case service.PlatformAnthropic:
			anthropicTarget = target
		}
	}
	if antigravityTarget != nil && anthropicTarget != nil {
		return &service.MixedChannelError{
			GroupID:         groupIDs[0],
			GroupName:       fmt.Sprintf("Group %d", groupIDs[0]),
			CurrentPlatform: antigravityTarget.Platform,
			OtherPlatform:   anthropicTarget.Platform,
		}
	}

	currentPlatform := ""
	if antigravityTarget != nil {
		currentPlatform = service.PlatformAntigravity
	} else if anthropicTarget != nil {
		currentPlatform = service.PlatformAnthropic
	}
	if currentPlatform == "" {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT DISTINCT ag.group_id, a.platform
		FROM account_groups ag
		JOIN accounts a ON a.id = ag.account_id
		WHERE ag.group_id = ANY($1)
		  AND a.deleted_at IS NULL
		  AND NOT (a.id = ANY($2))`, pq.Array(groupIDs), pq.Array(targetIDs))
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var groupID int64
		var other string
		if err := rows.Scan(&groupID, &other); err != nil {
			return err
		}
		if (other == service.PlatformAntigravity || other == service.PlatformAnthropic) && other != currentPlatform {
			return &service.MixedChannelError{GroupID: groupID, GroupName: fmt.Sprintf("Group %d", groupID), CurrentPlatform: currentPlatform, OtherPlatform: other}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return nil
}

type accountGroupQueryOptions struct {
	status      string
	schedulable bool
	platforms   []string // 允许的多个平台，空切片表示不进行平台过滤
}

func (r *accountRepository) queryAccountsByGroup(ctx context.Context, groupID int64, opts accountGroupQueryOptions) ([]service.Account, error) {
	q := r.client.AccountGroup.Query().
		Where(dbaccountgroup.GroupIDEQ(groupID))

	// 通过 account_groups 中间表查询账号，并按需叠加状态/平台/调度能力过滤。
	preds := make([]dbpredicate.Account, 0, 6)
	preds = append(preds, dbaccount.DeletedAtIsNil())
	if opts.status != "" {
		preds = append(preds, dbaccount.StatusEQ(opts.status))
	}
	if len(opts.platforms) > 0 {
		preds = append(preds, dbaccount.PlatformIn(opts.platforms...))
	}
	if opts.schedulable {
		now := time.Now()
		preds = append(preds,
			dbaccount.SchedulableEQ(true),
			tempUnschedulablePredicate(),
			notExpiredPredicate(now),
			dbaccount.Or(dbaccount.OverloadUntilIsNil(), dbaccount.OverloadUntilLTE(now)),
			dbaccount.Or(dbaccount.RateLimitResetAtIsNil(), dbaccount.RateLimitResetAtLTE(now)),
		)
	}

	if len(preds) > 0 {
		q = q.Where(dbaccountgroup.HasAccountWith(preds...))
	}

	groups, err := q.
		Order(
			dbaccountgroup.ByPriority(),
			dbaccountgroup.ByAccountField(dbaccount.FieldPriority),
		).
		WithAccount().
		All(ctx)
	if err != nil {
		return nil, err
	}

	orderedIDs := make([]int64, 0, len(groups))
	accountMap := make(map[int64]*dbent.Account, len(groups))
	for _, ag := range groups {
		if ag.Edges.Account == nil {
			continue
		}
		if _, exists := accountMap[ag.AccountID]; exists {
			continue
		}
		accountMap[ag.AccountID] = ag.Edges.Account
		orderedIDs = append(orderedIDs, ag.AccountID)
	}

	accounts := make([]*dbent.Account, 0, len(orderedIDs))
	for _, id := range orderedIDs {
		if acc, ok := accountMap[id]; ok {
			accounts = append(accounts, acc)
		}
	}

	return r.accountsToService(ctx, accounts)
}

func (r *accountRepository) accountsToService(ctx context.Context, accounts []*dbent.Account) ([]service.Account, error) {
	if len(accounts) == 0 {
		return []service.Account{}, nil
	}

	accountIDs := make([]int64, 0, len(accounts))
	financeAccountIDs := make([]int64, 0, len(accounts))
	proxyIDs := make([]int64, 0, len(accounts))
	for _, acc := range accounts {
		accountIDs = append(accountIDs, acc.ID)
		if acc.CurrentFinanceProfileID != nil {
			financeAccountIDs = append(financeAccountIDs, acc.ID)
		}
		if acc.ProxyID != nil {
			proxyIDs = append(proxyIDs, *acc.ProxyID)
		}
	}

	proxyMap, err := r.loadProxies(ctx, proxyIDs)
	if err != nil {
		return nil, err
	}
	financeRuntimeByAccount, err := r.loadAccountFinanceRuntime(ctx, financeAccountIDs)
	if err != nil {
		return nil, err
	}
	// The lite admin list omits the group graph but keeps group ids, which
	// the client resolves to names. Only the ids are loaded in that case.
	groupsByAccount := map[int64][]*service.Group{}
	var groupIDsByAccount map[int64][]int64
	accountGroupsByAccount := map[int64][]service.AccountGroup{}
	ollamaCloudListMetadataByAccount := map[int64]ollamaCloudListMetadata{}
	if accountListSkipsGroups(ctx) {
		if service.BasicAccountGroupRefsFromContext(ctx) {
			groupsByAccount, groupIDsByAccount, err = r.loadBasicAccountGroupRefs(ctx, accountIDs)
		} else {
			groupIDsByAccount, err = r.loadAccountGroupIDsBulk(ctx, accountIDs)
		}
		if err != nil {
			return nil, err
		}
		ollamaCloudListMetadataByAccount, err = r.loadOllamaCloudListMetadata(ctx, accountIDs)
		if err != nil {
			return nil, err
		}
	} else {
		groupsByAccount, groupIDsByAccount, accountGroupsByAccount, err = r.loadAccountGroups(ctx, accountIDs)
		if err != nil {
			return nil, err
		}
	}

	outAccounts := make([]service.Account, 0, len(accounts))
	for _, acc := range accounts {
		out := accountEntityToService(acc)
		if out == nil {
			continue
		}
		if accountListSkipsGroups(ctx) {
			if metadata, ok := ollamaCloudListMetadataByAccount[acc.ID]; ok {
				out.OllamaCloudUsageEligible = metadata.eligible
				out.OllamaCloudSessionConfigured = metadata.sessionConfigured
				openCodeGoEligible := metadata.openCodeGoEligible
				out.OpenCodeGoUsageEligible = &openCodeGoEligible
			}
		}
		if acc.ProxyID != nil {
			if proxy, ok := proxyMap[*acc.ProxyID]; ok {
				out.Proxy = proxy
			}
		}
		if groups, ok := groupsByAccount[acc.ID]; ok {
			out.Groups = groups
		}
		if groupIDs, ok := groupIDsByAccount[acc.ID]; ok {
			out.GroupIDs = groupIDs
		}
		if ags, ok := accountGroupsByAccount[acc.ID]; ok {
			out.AccountGroups = ags
		}
		if runtime, ok := financeRuntimeByAccount[acc.ID]; ok {
			out.FinanceCostMode = runtime.CostMode
			out.FinanceProtocolVersionID = cloneRepositoryInt64(runtime.ProtocolVersionID)
			out.FinanceProtocolConfig = runtime.ProtocolConfig
		}
		outAccounts = append(outAccounts, *out)
	}

	return outAccounts, nil
}

type ollamaCloudListMetadata struct {
	eligible           bool
	sessionConfigured  bool
	openCodeGoEligible bool
}

// loadOllamaCloudListMetadata reads only the non-secret credential subfields
// (base_url, account_mode, and session_cookie presence) needed by the compact
// admin list for Ollama Cloud and OpenCode Go usage eligibility. The
// credentials JSON value itself never leaves SQL.
func (r *accountRepository) loadOllamaCloudListMetadata(ctx context.Context, accountIDs []int64) (map[int64]ollamaCloudListMetadata, error) {
	result := make(map[int64]ollamaCloudListMetadata, len(accountIDs))
	if len(accountIDs) == 0 {
		return result, nil
	}
	placeholders := make([]string, len(accountIDs))
	args := make([]any, len(accountIDs))
	for i, id := range accountIDs {
		placeholders[i] = fmt.Sprintf("$%d", i+1)
		args[i] = id
	}
	// CAST of the JSON value preserves its quotes, allowing both PostgreSQL and
	// SQLite to distinguish string subfields from malformed non-string values.
	// Match strings.TrimSpace for the credential-presence response contract.
	const whitespace = " \t\n\r\v\f\u0085  " +
		"           " +
		"    　"
	trimArg := fmt.Sprintf("$%d", len(args)+1)
	args = append(args, whitespace)
	query := "SELECT id, platform, type, " +
		"CASE WHEN CAST(credentials -> 'base_url' AS TEXT) LIKE '\"%' THEN credentials ->> 'base_url' ELSE NULL END, " +
		"CASE WHEN CAST(credentials -> 'account_mode' AS TEXT) LIKE '\"%' THEN credentials ->> 'account_mode' ELSE NULL END, " +
		"CASE WHEN CAST(credentials -> 'session_cookie' AS TEXT) LIKE '\"%' " +
		"THEN COALESCE(LTRIM(RTRIM(credentials ->> 'session_cookie', " + trimArg + "), " + trimArg + "), '') <> '' ELSE FALSE END " +
		"FROM accounts WHERE deleted_at IS NULL AND id IN (" + strings.Join(placeholders, ",") + ")"
	exec := r.sql
	if tx := dbent.TxFromContext(ctx); tx != nil {
		exec = tx.Client()
	} else if exec == nil {
		exec = r.client
	}
	rows, err := exec.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var accountID int64
		var platform, accountType string
		var baseURL, accountMode sql.NullString
		var sessionConfigured bool
		if err = rows.Scan(&accountID, &platform, &accountType, &baseURL, &accountMode, &sessionConfigured); err != nil {
			return nil, err
		}
		credentials := map[string]any{}
		if baseURL.Valid {
			credentials["base_url"] = baseURL.String
		}
		if accountMode.Valid {
			credentials["account_mode"] = accountMode.String
		}
		probe := &service.Account{
			Platform:    platform,
			Type:        accountType,
			Credentials: credentials,
		}
		result[accountID] = ollamaCloudListMetadata{
			eligible:           service.IsOllamaCloudUsageAccount(probe),
			sessionConfigured:  sessionConfigured,
			openCodeGoEligible: service.IsOpenCodeGoUsageAccount(probe),
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

type accountFinanceRuntime struct {
	CostMode          string
	ProtocolVersionID *int64
	ProtocolConfig    *service.FinanceProtocolConfig
}

func (r *accountRepository) loadAccountFinanceRuntime(ctx context.Context, accountIDs []int64) (map[int64]accountFinanceRuntime, error) {
	result := make(map[int64]accountFinanceRuntime)
	if len(accountIDs) == 0 {
		return result, nil
	}
	rows, err := r.sql.QueryContext(ctx, `
SELECT a.id,p.cost_mode,p.protocol_version_id,v.config
FROM accounts a
JOIN account_finance_profiles p ON p.id=a.current_finance_profile_id
LEFT JOIN upstream_finance_protocol_versions v ON v.id=p.protocol_version_id
WHERE a.id=ANY($1)`, pq.Array(accountIDs))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var accountID int64
		var costMode string
		var protocolVersionID sql.NullInt64
		var configJSON []byte
		if err = rows.Scan(&accountID, &costMode, &protocolVersionID, &configJSON); err != nil {
			return nil, err
		}
		item := accountFinanceRuntime{CostMode: costMode, ProtocolVersionID: nullInt64Pointer(protocolVersionID)}
		if len(configJSON) > 0 {
			var config service.FinanceProtocolConfig
			if err = json.Unmarshal(configJSON, &config); err != nil {
				return nil, fmt.Errorf("decode account %d finance protocol config: %w", accountID, err)
			}
			item.ProtocolConfig = &config
		}
		result[accountID] = item
	}
	return result, rows.Err()
}

func tempUnschedulablePredicate() dbpredicate.Account {
	return dbpredicate.Account(func(s *entsql.Selector) {
		col := s.C("temp_unschedulable_until")
		s.Where(entsql.Or(
			entsql.IsNull(col),
			entsql.LTE(col, entsql.Expr("NOW()")),
		))
		// A Team workspace block is authoritative across every linked account;
		// keep all non-cleared events out of every scheduler candidate query.
		credentials := s.C("credentials")
		s.Where(entsql.P(func(b *entsql.Builder) {
			b.WriteString("NOT EXISTS (SELECT 1 FROM openai_team_block_events AS tb WHERE tb.state <> 'cleared' AND tb.team_id = ").
				Ident(credentials).
				WriteString("->>'chatgpt_account_id')")
		}))
	})
}

func notExpiredPredicate(now time.Time) dbpredicate.Account {
	return dbaccount.Or(
		dbaccount.ExpiresAtIsNil(),
		dbaccount.ExpiresAtGT(now),
		dbaccount.AutoPauseOnExpiredEQ(false),
	)
}

func (r *accountRepository) loadProxies(ctx context.Context, proxyIDs []int64) (map[int64]*service.Proxy, error) {
	proxyMap := make(map[int64]*service.Proxy)
	proxyIDs = uniquePositiveInt64s(proxyIDs)
	if len(proxyIDs) == 0 {
		return proxyMap, nil
	}

	client := clientFromContext(ctx, r.client)
	for start := 0; start < len(proxyIDs); start += postgresParameterBatchSize {
		end := start + postgresParameterBatchSize
		if end > len(proxyIDs) {
			end = len(proxyIDs)
		}
		proxies, err := client.Proxy.Query().Where(dbproxy.IDIn(proxyIDs[start:end]...)).All(ctx)
		if err != nil {
			return nil, err
		}
		for _, p := range proxies {
			proxyMap[p.ID] = proxyEntityToService(p)
		}
	}
	return proxyMap, nil
}

func (r *accountRepository) loadAccountGroups(ctx context.Context, accountIDs []int64) (map[int64][]*service.Group, map[int64][]int64, map[int64][]service.AccountGroup, error) {
	groupsByAccount := make(map[int64][]*service.Group)
	groupIDsByAccount := make(map[int64][]int64)
	accountGroupsByAccount := make(map[int64][]service.AccountGroup)

	accountIDs = uniquePositiveInt64s(accountIDs)
	if len(accountIDs) == 0 {
		return groupsByAccount, groupIDsByAccount, accountGroupsByAccount, nil
	}

	client := clientFromContext(ctx, r.client)
	for start := 0; start < len(accountIDs); start += postgresParameterBatchSize {
		end := start + postgresParameterBatchSize
		if end > len(accountIDs) {
			end = len(accountIDs)
		}
		entries, err := client.AccountGroup.Query().
			Where(dbaccountgroup.AccountIDIn(accountIDs[start:end]...)).
			Order(dbaccountgroup.ByAccountID(), dbaccountgroup.ByPriority(), dbaccountgroup.ByGroupID()).
			All(ctx)
		if err != nil {
			return nil, nil, nil, err
		}
		groupIDs := make([]int64, 0, len(entries))
		for _, ag := range entries {
			groupIDs = append(groupIDs, ag.GroupID)
		}
		groupMap, err := r.loadGroups(ctx, groupIDs)
		if err != nil {
			return nil, nil, nil, err
		}

		for _, ag := range entries {
			groupSvc := groupMap[ag.GroupID]
			agSvc := service.AccountGroup{
				AccountID: ag.AccountID,
				GroupID:   ag.GroupID,
				Priority:  ag.Priority,
				CreatedAt: ag.CreatedAt,
				Group:     groupSvc,
			}
			accountGroupsByAccount[ag.AccountID] = append(accountGroupsByAccount[ag.AccountID], agSvc)
			groupIDsByAccount[ag.AccountID] = append(groupIDsByAccount[ag.AccountID], ag.GroupID)
			if groupSvc != nil {
				groupsByAccount[ag.AccountID] = append(groupsByAccount[ag.AccountID], groupSvc)
			}
		}
	}

	return groupsByAccount, groupIDsByAccount, accountGroupsByAccount, nil
}

func (r *accountRepository) loadGroups(ctx context.Context, groupIDs []int64) (map[int64]*service.Group, error) {
	groupMap := make(map[int64]*service.Group)
	groupIDs = uniquePositiveInt64s(groupIDs)
	if len(groupIDs) == 0 {
		return groupMap, nil
	}

	client := clientFromContext(ctx, r.client)
	for start := 0; start < len(groupIDs); start += postgresParameterBatchSize {
		end := start + postgresParameterBatchSize
		if end > len(groupIDs) {
			end = len(groupIDs)
		}
		groups, err := client.Group.Query().Where(dbgroup.IDIn(groupIDs[start:end]...)).All(ctx)
		if err != nil {
			return nil, err
		}
		for _, g := range groups {
			groupMap[g.ID] = groupEntityToService(g)
		}
	}
	return groupMap, nil
}

// loadAccountGroupIDsBulk returns group ids per account without loading the
// group entities or the account_group priority graph.
func (r *accountRepository) loadAccountGroupIDsBulk(ctx context.Context, accountIDs []int64) (map[int64][]int64, error) {
	groupIDsByAccount := make(map[int64][]int64)
	accountIDs = uniquePositiveInt64s(accountIDs)
	if len(accountIDs) == 0 {
		return groupIDsByAccount, nil
	}
	// Reads go through the transaction in ctx when there is one, matching the other loaders.
	client := clientFromContext(ctx, r.client)
	for start := 0; start < len(accountIDs); start += postgresParameterBatchSize {
		end := start + postgresParameterBatchSize
		if end > len(accountIDs) {
			end = len(accountIDs)
		}
		entries, err := client.AccountGroup.Query().
			Where(dbaccountgroup.AccountIDIn(accountIDs[start:end]...)).
			Order(dbaccountgroup.ByAccountID(), dbaccountgroup.ByPriority(), dbaccountgroup.ByGroupID()).
			All(ctx)
		if err != nil {
			return nil, err
		}
		for _, ag := range entries {
			groupIDsByAccount[ag.AccountID] = append(groupIDsByAccount[ag.AccountID], ag.GroupID)
		}
	}
	return groupIDsByAccount, nil
}

func (r *accountRepository) loadAccountGroupIDs(ctx context.Context, accountID int64) ([]int64, error) {
	entries, err := clientFromContext(ctx, r.client).AccountGroup.
		Query().
		Where(dbaccountgroup.AccountIDEQ(accountID)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(entries))
	for _, entry := range entries {
		ids = append(ids, entry.GroupID)
	}
	return ids, nil
}

func mergeGroupIDs(a []int64, b []int64) []int64 {
	seen := make(map[int64]struct{}, len(a)+len(b))
	out := make([]int64, 0, len(a)+len(b))
	for _, id := range a {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	for _, id := range b {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

func buildSchedulerGroupPayload(groupIDs []int64) map[string]any {
	if len(groupIDs) == 0 {
		return nil
	}
	return map[string]any{"group_ids": groupIDs}
}

func accountEntityToService(m *dbent.Account) *service.Account {
	if m == nil {
		return nil
	}

	rateMultiplier := m.RateMultiplier

	return &service.Account{
		ID:                              m.ID,
		Name:                            m.Name,
		Notes:                           m.Notes,
		Platform:                        m.Platform,
		Type:                            m.Type,
		Credentials:                     copyJSONMap(m.Credentials),
		Extra:                           copyJSONMap(m.Extra),
		ProxyID:                         m.ProxyID,
		ProxyFallbackOriginID:           m.ProxyFallbackOriginID,
		Concurrency:                     m.Concurrency,
		Priority:                        m.Priority,
		RateMultiplier:                  &rateMultiplier,
		UpstreamCostMultiplier:          m.UpstreamCostMultiplier,
		UpstreamCostMultiplierUpdatedAt: m.UpstreamCostMultiplierUpdatedAt,
		UpstreamCostMultiplierChangeID:  m.UpstreamCostMultiplierChangeID,
		UpstreamCostMultiplierSource:    m.UpstreamCostMultiplierSource,
		CurrentFinanceProfileID:         m.CurrentFinanceProfileID,
		LoadFactor:                      m.LoadFactor,
		Status:                          m.Status,
		ErrorMessage:                    derefString(m.ErrorMessage),
		LastUsedAt:                      m.LastUsedAt,
		ExpiresAt:                       m.ExpiresAt,
		AutoPauseOnExpired:              m.AutoPauseOnExpired,
		CreatedAt:                       m.CreatedAt,
		UpdatedAt:                       m.UpdatedAt,
		Schedulable:                     m.Schedulable,
		RateLimitedAt:                   m.RateLimitedAt,
		RateLimitResetAt:                m.RateLimitResetAt,
		OverloadUntil:                   m.OverloadUntil,
		TempUnschedulableUntil:          m.TempUnschedulableUntil,
		TempUnschedulableReason:         derefString(m.TempUnschedulableReason),
		SessionWindowStart:              m.SessionWindowStart,
		SessionWindowEnd:                m.SessionWindowEnd,
		SessionWindowStatus:             derefString(m.SessionWindowStatus),
		ParentAccountID:                 m.ParentAccountID,
		QuotaDimension:                  string(m.QuotaDimension),
	}
}

func normalizeJSONMap(in map[string]any) map[string]any {
	if in == nil {
		return map[string]any{}
	}
	return in
}

func copyJSONMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func joinClauses(clauses []string, sep string) string {
	if len(clauses) == 0 {
		return ""
	}
	out := clauses[0]
	for i := 1; i < len(clauses); i++ {
		out += sep + clauses[i]
	}
	return out
}

func itoa(v int) string {
	return strconv.Itoa(v)
}

// FindByExtraField 根据 extra 字段中的键值对查找账号。
// 使用 PostgreSQL JSONB @> 操作符进行高效查询（需要 GIN 索引支持）。
//
// FindByExtraField finds accounts by key-value pairs in the extra field.
// Uses PostgreSQL JSONB @> operator for efficient queries (requires GIN index).
func (r *accountRepository) FindByExtraField(ctx context.Context, key string, value any) ([]service.Account, error) {
	accounts, err := r.client.Account.Query().
		Where(
			dbaccount.DeletedAtIsNil(),
			func(s *entsql.Selector) {
				path := sqljson.Path(key)
				switch v := value.(type) {
				case string:
					preds := []*entsql.Predicate{sqljson.ValueEQ(dbaccount.FieldExtra, v, path)}
					if parsed, err := strconv.ParseInt(v, 10, 64); err == nil {
						preds = append(preds, sqljson.ValueEQ(dbaccount.FieldExtra, parsed, path))
					}
					if len(preds) == 1 {
						s.Where(preds[0])
					} else {
						s.Where(entsql.Or(preds...))
					}
				case int:
					s.Where(entsql.Or(
						sqljson.ValueEQ(dbaccount.FieldExtra, v, path),
						sqljson.ValueEQ(dbaccount.FieldExtra, strconv.Itoa(v), path),
					))
				case int64:
					s.Where(entsql.Or(
						sqljson.ValueEQ(dbaccount.FieldExtra, v, path),
						sqljson.ValueEQ(dbaccount.FieldExtra, strconv.FormatInt(v, 10), path),
					))
				case json.Number:
					if parsed, err := v.Int64(); err == nil {
						s.Where(entsql.Or(
							sqljson.ValueEQ(dbaccount.FieldExtra, parsed, path),
							sqljson.ValueEQ(dbaccount.FieldExtra, v.String(), path),
						))
					} else {
						s.Where(sqljson.ValueEQ(dbaccount.FieldExtra, v.String(), path))
					}
				default:
					s.Where(sqljson.ValueEQ(dbaccount.FieldExtra, value, path))
				}
			},
		).
		All(ctx)
	if err != nil {
		return nil, translatePersistenceError(err, service.ErrAccountNotFound, nil)
	}

	return r.accountsToService(ctx, accounts)
}

// nowUTC is a SQL expression to generate a UTC RFC3339 timestamp string.
const nowUTC = `to_char(NOW() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')`

// dailyExpiredExpr is a SQL expression that evaluates to TRUE when daily quota period has expired.
// Supports both rolling (24h from start) and fixed (pre-computed reset_at) modes.
const dailyExpiredExpr = `(
	CASE WHEN COALESCE(extra->>'quota_daily_reset_mode', 'rolling') = 'fixed'
	THEN NOW() >= COALESCE((extra->>'quota_daily_reset_at')::timestamptz, '1970-01-01'::timestamptz)
	ELSE COALESCE((extra->>'quota_daily_start')::timestamptz, '1970-01-01'::timestamptz)
		+ '24 hours'::interval <= NOW()
	END
)`

// weeklyExpiredExpr is a SQL expression that evaluates to TRUE when weekly quota period has expired.
const weeklyExpiredExpr = `(
	CASE WHEN COALESCE(extra->>'quota_weekly_reset_mode', 'rolling') = 'fixed'
	THEN NOW() >= COALESCE((extra->>'quota_weekly_reset_at')::timestamptz, '1970-01-01'::timestamptz)
	ELSE COALESCE((extra->>'quota_weekly_start')::timestamptz, '1970-01-01'::timestamptz)
		+ '168 hours'::interval <= NOW()
	END
)`

// nextDailyResetAtExpr is a SQL expression to compute the next daily reset_at when a reset occurs.
// For fixed mode: computes the next future reset time based on NOW(), timezone, and configured hour.
// This correctly handles long-inactive accounts by jumping directly to the next valid reset point.
const nextDailyResetAtExpr = `(
	CASE WHEN COALESCE(extra->>'quota_daily_reset_mode', 'rolling') = 'fixed'
	THEN to_char((
		-- Compute today's reset point in the configured timezone, then pick next future one
		CASE WHEN NOW() >= (
			date_trunc('day', NOW() AT TIME ZONE COALESCE(extra->>'quota_reset_timezone', 'UTC'))
			+ (COALESCE((extra->>'quota_daily_reset_hour')::int, 0) || ' hours')::interval
		) AT TIME ZONE COALESCE(extra->>'quota_reset_timezone', 'UTC')
		-- NOW() is at or past today's reset point → next reset is tomorrow
		THEN (
			date_trunc('day', NOW() AT TIME ZONE COALESCE(extra->>'quota_reset_timezone', 'UTC'))
			+ (COALESCE((extra->>'quota_daily_reset_hour')::int, 0) || ' hours')::interval
			+ '1 day'::interval
		) AT TIME ZONE COALESCE(extra->>'quota_reset_timezone', 'UTC')
		-- NOW() is before today's reset point → next reset is today
		ELSE (
			date_trunc('day', NOW() AT TIME ZONE COALESCE(extra->>'quota_reset_timezone', 'UTC'))
			+ (COALESCE((extra->>'quota_daily_reset_hour')::int, 0) || ' hours')::interval
		) AT TIME ZONE COALESCE(extra->>'quota_reset_timezone', 'UTC')
		END
	) AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"')
	ELSE NULL END
)`

// nextWeeklyResetAtExpr is a SQL expression to compute the next weekly reset_at when a reset occurs.
// For fixed mode: computes the next future reset time based on NOW(), timezone, configured day and hour.
// This correctly handles long-inactive accounts by jumping directly to the next valid reset point.
const nextWeeklyResetAtExpr = `(
	CASE WHEN COALESCE(extra->>'quota_weekly_reset_mode', 'rolling') = 'fixed'
	THEN to_char((
		-- Compute this week's reset point in the configured timezone
		-- Step 1: get today's date at reset hour in configured tz
		-- Step 2: compute days forward to target weekday
		-- Step 3: if same day but past reset hour, advance 7 days
		CASE
		WHEN (
			-- days_forward = (target_day - current_day + 7) % 7
			(COALESCE((extra->>'quota_weekly_reset_day')::int, 1)
			 - EXTRACT(DOW FROM NOW() AT TIME ZONE COALESCE(extra->>'quota_reset_timezone', 'UTC'))::int
			 + 7) % 7
		) = 0 AND NOW() >= (
			date_trunc('day', NOW() AT TIME ZONE COALESCE(extra->>'quota_reset_timezone', 'UTC'))
			+ (COALESCE((extra->>'quota_weekly_reset_hour')::int, 0) || ' hours')::interval
		) AT TIME ZONE COALESCE(extra->>'quota_reset_timezone', 'UTC')
		-- Same weekday and past reset hour → next week
		THEN (
			date_trunc('day', NOW() AT TIME ZONE COALESCE(extra->>'quota_reset_timezone', 'UTC'))
			+ (COALESCE((extra->>'quota_weekly_reset_hour')::int, 0) || ' hours')::interval
			+ '7 days'::interval
		) AT TIME ZONE COALESCE(extra->>'quota_reset_timezone', 'UTC')
		ELSE (
			-- Advance to target weekday this week (or next if days_forward > 0)
			date_trunc('day', NOW() AT TIME ZONE COALESCE(extra->>'quota_reset_timezone', 'UTC'))
			+ (COALESCE((extra->>'quota_weekly_reset_hour')::int, 0) || ' hours')::interval
			+ ((
				(COALESCE((extra->>'quota_weekly_reset_day')::int, 1)
				 - EXTRACT(DOW FROM NOW() AT TIME ZONE COALESCE(extra->>'quota_reset_timezone', 'UTC'))::int
				 + 7) % 7
			) || ' days')::interval
		) AT TIME ZONE COALESCE(extra->>'quota_reset_timezone', 'UTC')
		END
	) AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"')
	ELSE NULL END
)`

// IncrementQuotaUsed 原子递增账号的配额用量（总/日/周三个维度）
// 日/周额度在周期过期时自动重置为 0 再递增。
// 支持滚动窗口（rolling）和固定时间（fixed）两种重置模式。
func (r *accountRepository) IncrementQuotaUsed(ctx context.Context, id int64, amount float64) error {
	rows, err := r.sql.QueryContext(ctx,
		`UPDATE accounts SET extra = (
			COALESCE(extra, '{}'::jsonb)
			-- 总额度：始终递增
			|| jsonb_build_object('quota_used', COALESCE((extra->>'quota_used')::numeric, 0) + $1)
			-- 池模式上游预存余额：按账号实际花费实时扣减
			|| CASE WHEN COALESCE((extra->>'upstream_prepaid_amount')::numeric, 0) > 0 AND COALESCE((credentials->>'pool_mode')::boolean, false) THEN
				jsonb_build_object(
					'upstream_prepaid_amount',
					GREATEST(COALESCE((extra->>'upstream_prepaid_amount')::numeric, 0) - $1, 0)
				)
			ELSE '{}'::jsonb END
			-- 日额度：仅在 quota_daily_limit > 0 时处理
			|| CASE WHEN COALESCE((extra->>'quota_daily_limit')::numeric, 0) > 0 THEN
				jsonb_build_object(
					'quota_daily_used',
					CASE WHEN `+dailyExpiredExpr+`
					THEN $1
					ELSE COALESCE((extra->>'quota_daily_used')::numeric, 0) + $1 END,
					'quota_daily_start',
					CASE WHEN `+dailyExpiredExpr+`
					THEN `+nowUTC+`
					ELSE COALESCE(extra->>'quota_daily_start', `+nowUTC+`) END
				)
				-- 固定模式重置时更新下次重置时间
				|| CASE WHEN `+dailyExpiredExpr+` AND `+nextDailyResetAtExpr+` IS NOT NULL
				   THEN jsonb_build_object('quota_daily_reset_at', `+nextDailyResetAtExpr+`)
				   ELSE '{}'::jsonb END
			ELSE '{}'::jsonb END
			-- 周额度：仅在 quota_weekly_limit > 0 时处理
			|| CASE WHEN COALESCE((extra->>'quota_weekly_limit')::numeric, 0) > 0 THEN
				jsonb_build_object(
					'quota_weekly_used',
					CASE WHEN `+weeklyExpiredExpr+`
					THEN $1
					ELSE COALESCE((extra->>'quota_weekly_used')::numeric, 0) + $1 END,
					'quota_weekly_start',
					CASE WHEN `+weeklyExpiredExpr+`
					THEN `+nowUTC+`
					ELSE COALESCE(extra->>'quota_weekly_start', `+nowUTC+`) END
				)
				-- 固定模式重置时更新下次重置时间
				|| CASE WHEN `+weeklyExpiredExpr+` AND `+nextWeeklyResetAtExpr+` IS NOT NULL
				   THEN jsonb_build_object('quota_weekly_reset_at', `+nextWeeklyResetAtExpr+`)
				   ELSE '{}'::jsonb END
			ELSE '{}'::jsonb END
		), updated_at = NOW()
		WHERE id = $2 AND deleted_at IS NULL
		RETURNING
			COALESCE((extra->>'quota_used')::numeric, 0),
			COALESCE((extra->>'quota_limit')::numeric, 0)`,
		amount, id)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()

	var newUsed, limit float64
	if rows.Next() {
		if err := rows.Scan(&newUsed, &limit); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}

	// 任一维度配额刚超限时触发调度快照刷新
	if limit > 0 && newUsed >= limit && (newUsed-amount) < limit {
		if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
			logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue quota exceeded failed: account=%d err=%v", id, err)
		}
	}
	return nil
}

// ResetQuotaUsedAndClearRateLimitCooldown 重置账号所有维度的配额用量为 0，并在同一条语句内
// 清除账号级限流冷却，使显式重置后账号可立即重新参与调度。
// 保留固定重置模式的配置字段（quota_daily_reset_mode 等），仅清零用量和窗口起始时间；
// 保留过载（overload_until）与临时不可调度（temp_unschedulable_*）等其他调度阻塞状态。
// 账号不存在（软删除或 id 缺失）时返回 ErrAccountNotFound，且不写入 scheduler_outbox。
func (r *accountRepository) ResetQuotaUsedAndClearRateLimitCooldown(ctx context.Context, id int64) error {
	result, err := r.sql.ExecContext(ctx,
		`UPDATE accounts SET extra = (
			COALESCE(extra, '{}'::jsonb)
			|| '{"quota_used": 0, "quota_daily_used": 0, "quota_weekly_used": 0}'::jsonb
		) - 'quota_daily_start' - 'quota_weekly_start' - 'quota_daily_reset_at' - 'quota_weekly_reset_at',
		rate_limited_at = NULL, rate_limit_reset_at = NULL, updated_at = NOW()
		WHERE id = $1 AND deleted_at IS NULL`,
		id)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return service.ErrAccountNotFound
	}
	// 重置配额后触发调度快照刷新，使账号重新参与调度
	if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue quota reset failed: account=%d err=%v", id, err)
	}
	r.syncSchedulerAccountSnapshot(ctx, id)
	return nil
}
