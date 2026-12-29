package repository

import (
	"context"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	dbaccount "github.com/Wei-Shaw/sub2api/ent/account"
	"github.com/Wei-Shaw/sub2api/ent/adminduplicateoperation"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// FindAdminDuplicateOperation returns the committed duplicate operation for
// operationID, or nil when no operation has that ID.
func (r *accountRepository) FindAdminDuplicateOperation(ctx context.Context, operationID string) (*service.AdminDuplicateOperation, error) {
	client := clientFromContext(ctx, r.client)
	row, err := client.AdminDuplicateOperation.Query().
		Where(adminduplicateoperation.IDEQ(operationID)).
		Only(ctx)
	if dbent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &service.AdminDuplicateOperation{
		OperationID:  row.ID,
		ResourceKind: row.ResourceKind,
		Fingerprint:  row.Fingerprint,
		TargetID:     row.TargetID,
		CreatedAt:    row.CreatedAt,
	}, nil
}

// CreateDuplicateCopy commits the copied account, the audit and finance rows
// when an upstream cost multiplier is set, and the operation record in one
// transaction. A duplicate operation ID fails the transaction, so the copy is
// rolled back and never persisted twice.
func (r *accountRepository) CreateDuplicateCopy(ctx context.Context, account *service.Account, operation *service.AdminDuplicateOperation, operatorID *int64) error {
	if account == nil || operation == nil {
		return service.ErrAccountNilInput
	}
	tx, err := clientFromContext(ctx, r.client).Tx(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	txClient := tx.Client()

	builder := txClient.Account.Create().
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
		SetQuotaDimension(dbaccount.QuotaDimension(account.QuotaDimensionOrDefault()))
	if account.RateMultiplier != nil {
		builder.SetRateMultiplier(*account.RateMultiplier)
	}
	if account.LoadFactor != nil {
		builder.SetLoadFactor(*account.LoadFactor)
	}
	if account.ProxyID != nil {
		builder.SetProxyID(*account.ProxyID)
	}
	if account.ExpiresAt != nil {
		builder.SetExpiresAt(*account.ExpiresAt)
	}
	audited := account.UpstreamCostMultiplier != nil && account.UpstreamCostMultiplierUpdatedAt != nil
	if audited {
		builder.SetUpstreamCostMultiplier(*account.UpstreamCostMultiplier).
			SetUpstreamCostMultiplierUpdatedAt(*account.UpstreamCostMultiplierUpdatedAt)
	}

	created, err := builder.Save(ctx)
	if err != nil {
		return translatePersistenceError(err, service.ErrAccountNotFound, nil)
	}

	var auditChangeID, profileID int64
	if audited {
		auditChangeID, profileID, err = createDuplicateMultiplierRecords(ctx, txClient, created.ID, account, operatorID)
		if err != nil {
			return err
		}
		if _, err = txClient.Account.UpdateOneID(created.ID).
			SetUpstreamCostMultiplierChangeID(auditChangeID).
			SetUpstreamCostMultiplierSource("account_config").
			SetCurrentFinanceProfileID(profileID).
			Save(ctx); err != nil {
			return err
		}
	}

	if _, err = txClient.AdminDuplicateOperation.Create().
		SetID(operation.OperationID).
		SetResourceKind(operation.ResourceKind).
		SetFingerprint(operation.Fingerprint).
		SetTargetID(created.ID).
		Save(ctx); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}

	account.ID = created.ID
	account.CreatedAt = created.CreatedAt
	account.UpdatedAt = created.UpdatedAt
	operation.TargetID = created.ID
	if audited {
		account.UpstreamCostMultiplierChangeID = &auditChangeID
		account.UpstreamCostMultiplierSource = "account_config"
		account.CurrentFinanceProfileID = &profileID
	}
	if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountChanged, &account.ID, nil, buildSchedulerGroupPayload(account.GroupIDs)); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue account duplicate failed: account=%d err=%v", account.ID, err)
	}
	return nil
}

// createDuplicateMultiplierRecords writes the "created" multiplier audit row and
// the finance profile that CreateWithUpstreamMultiplierAudit writes for a new
// account. It returns the audit row ID and the profile ID.
func createDuplicateMultiplierRecords(ctx context.Context, txClient *dbent.Client, accountID int64, account *service.Account, operatorID *int64) (int64, int64, error) {
	audit := txClient.AccountUpstreamMultiplierChange.Create().
		SetAccountID(accountID).
		SetNewMultiplier(*account.UpstreamCostMultiplier).
		SetChangeType("created").
		SetEffectiveAt(*account.UpstreamCostMultiplierUpdatedAt).
		SetReason("复制账号时复制上游成本倍率")
	if operatorID != nil {
		audit.SetOperatorID(*operatorID)
	}
	auditCreated, err := audit.Save(ctx)
	if err != nil {
		return 0, 0, err
	}
	profile := txClient.AccountFinanceProfile.Create().
		SetAccountID(accountID).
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
		SetReason("复制账号时初始化财务配置")
	if operatorID != nil {
		profile.SetCreatedBy(*operatorID)
	}
	profileCreated, err := profile.Save(ctx)
	if err != nil {
		return 0, 0, err
	}
	return auditCreated.ID, profileCreated.ID, nil
}
