package repository

// 移植自上游 de27905e8 usage_log_repo_insert_shape_unit_test.go，按 CCAI 的单文件 usage_log_repo.go 适配；
// 另加 V03-R11 五个审计字段的参数位置断言。

import (
	"context"
	"database/sql"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

var (
	usageLogStaticInsertShapeRe = regexp.MustCompile(`(?s)INSERT INTO usage_logs \((.*?)\) VALUES \((.*?)\)`)
	usageLogPlaceholderRe       = regexp.MustCompile(`\$(\d+)`)
)

func newUsageLogSQLCapturingMock(t *testing.T, captured *[]string) (*sql.DB, sqlmock.Sqlmock) {
	t.Helper()
	matcher := sqlmock.QueryMatcherFunc(func(_, actualSQL string) error {
		*captured = append(*captured, actualSQL)
		return nil
	})
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(matcher))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db, mock
}

// requireStaticInsertMatchesArgTypes 断言手写 INSERT 的列数与占位符数都等于 usageLogInsertArgTypes，
// 且占位符恰为 $1..$N 各出现一次。合并其他分支加列时漏补占位符会在这里失败。
func requireStaticInsertMatchesArgTypes(t *testing.T, query string) {
	t.Helper()
	m := usageLogStaticInsertShapeRe.FindStringSubmatch(query)
	require.Len(t, m, 3, "unrecognised INSERT shape:\n%s", query)

	want := len(usageLogInsertArgTypes)
	columns := 0
	for _, col := range strings.Split(m[1], ",") {
		if strings.TrimSpace(col) != "" {
			columns++
		}
	}
	require.Equal(t, want, columns, "INSERT column list must match usageLogInsertArgTypes")

	seen := make(map[int]struct{}, want)
	for _, ph := range usageLogPlaceholderRe.FindAllStringSubmatch(m[2], -1) {
		n, err := strconv.Atoi(ph[1])
		require.NoError(t, err)
		_, dup := seen[n]
		require.False(t, dup, "duplicate placeholder $%d", n)
		seen[n] = struct{}{}
	}
	require.Len(t, seen, want, "VALUES placeholder count must match usageLogInsertArgTypes")
	for i := 1; i <= want; i++ {
		_, ok := seen[i]
		require.True(t, ok, "missing placeholder $%d", i)
	}
}

func auditTestUsageLog() *service.UsageLog {
	responseModel := "claude-sonnet-4-20250514"
	mismatch := true
	sessionID := "sess-abc"
	effort := "max"
	upstreamRequestID := "req_abc"
	return &service.UsageLog{
		UserID:    1,
		APIKeyID:  2,
		AccountID: 3,
		RequestID: "client:insert-shape",
		Model:     "claude-3",
		UsageAuditFields: service.UsageAuditFields{
			UpstreamResponseModel:    &responseModel,
			UpstreamModelMismatch:    &mismatch,
			SessionID:                &sessionID,
			RequestedReasoningEffort: &effort,
			UpstreamRequestID:        &upstreamRequestID,
		},
		InputTokens: 10,
		CreatedAt:   time.Date(2026, 9, 2, 12, 0, 0, 0, time.UTC),
	}
}

func TestUsageLogStaticInsertShape_PlaceholdersMatchArgTypes(t *testing.T) {
	log := auditTestUsageLog()
	prepared := prepareUsageLogInsert(log)
	args := anySliceToDriverValues(prepared.args)

	t.Run("createSingle", func(t *testing.T) {
		var captured []string
		db, mock := newUsageLogSQLCapturingMock(t, &captured)
		repo := &usageLogRepository{sql: db}

		mock.ExpectQuery("INSERT INTO usage_logs").
			WithArgs(args...).
			WillReturnRows(sqlmock.NewRows([]string{"id", "created_at"}).AddRow(int64(1), log.CreatedAt))

		inserted, err := repo.createSingle(context.Background(), db, log)
		require.NoError(t, err)
		require.True(t, inserted)
		require.NoError(t, mock.ExpectationsWereMet())
		require.Len(t, captured, 1)
		requireStaticInsertMatchesArgTypes(t, captured[0])
	})

	t.Run("execUsageLogInsertNoResult", func(t *testing.T) {
		var captured []string
		db, mock := newUsageLogSQLCapturingMock(t, &captured)

		mock.ExpectExec("INSERT INTO usage_logs").
			WithArgs(args...).
			WillReturnResult(sqlmock.NewResult(0, 1))

		require.NoError(t, execUsageLogInsertNoResult(context.Background(), db, prepared))
		require.NoError(t, mock.ExpectationsWereMet())
		require.Len(t, captured, 1)
		requireStaticInsertMatchesArgTypes(t, captured[0])
	})
}

// TestUsageLogInsertQueries_ListAuditColumns 断言所有 INSERT/CTE 列清单（单条、批量、best-effort）都带上 5 个审计列。
func TestUsageLogInsertQueries_ListAuditColumns(t *testing.T) {
	prepared := prepareUsageLogInsert(auditTestUsageLog())
	batchQuery, batchArgs := buildUsageLogBatchInsertQuery([]string{"k"}, map[string]usageLogInsertPrepared{"k": prepared})
	bestEffortQuery, bestEffortArgs := buildUsageLogBestEffortInsertQuery([]usageLogInsertPrepared{prepared})
	require.Len(t, batchArgs, len(usageLogInsertArgTypes)+1)
	require.Len(t, bestEffortArgs, len(usageLogInsertArgTypes))

	for _, col := range []string{"upstream_response_model", "upstream_model_mismatch", "session_id", "requested_reasoning_effort", "upstream_request_id", "native_compaction_v2", "long_context_billing_applied", "ops_request_id"} {
		// 批量：input CTE 列、INSERT 列、SELECT 列各一次；best-effort：input CTE 列、INSERT 列、SELECT 列各一次。
		require.Equal(t, 3, strings.Count(batchQuery, col+"\n")+strings.Count(batchQuery, col+","), "batch query column %s", col)
		require.Equal(t, 3, strings.Count(bestEffortQuery, col+"\n")+strings.Count(bestEffortQuery, col+","), "best-effort query column %s", col)
		if col == "ops_request_id" {
			require.NotContains(t, usageLogSelectColumns, col) // internal correlation only
		} else {
			require.Contains(t, usageLogSelectColumns, col)
		}
	}
}

// TestPrepareUsageLogInsert_AuditArgWiring 钉住 5 个审计参数、native_compaction_v2 及 long_context_billing_applied 的位置和类型；
// 缺失时落 NULL / false 而不是空串。
func TestPrepareUsageLogInsert_AuditArgWiring(t *testing.T) {
	logWithLongCtx := auditTestUsageLog()
	logWithLongCtx.LongContextBillingApplied = true
	logWithLongCtx.OpsRequestID = "test-logical"
	prepared := prepareUsageLogInsert(logWithLongCtx)
	require.Len(t, prepared.args, len(usageLogInsertArgTypes))
	base := len(prepared.args) - 8
	require.Equal(t, "test-logical", prepared.args[base+7])
	require.Equal(t, "text", usageLogInsertArgTypes[base+7])

	wantText := map[int]string{0: "claude-sonnet-4-20250514", 2: "sess-abc", 3: "max", 4: "req_abc"}
	for offset, want := range wantText {
		arg, ok := prepared.args[base+offset].(sql.NullString)
		require.True(t, ok, "offset %d should be sql.NullString, got %T", offset, prepared.args[base+offset])
		require.True(t, arg.Valid)
		require.Equal(t, want, arg.String)
		require.Equal(t, "text", usageLogInsertArgTypes[base+offset])
	}
	mismatch, ok := prepared.args[base+1].(sql.NullBool)
	require.True(t, ok, "upstream_model_mismatch should be sql.NullBool, got %T", prepared.args[base+1])
	require.True(t, mismatch.Valid)
	require.True(t, mismatch.Bool)
	require.Equal(t, "boolean", usageLogInsertArgTypes[base+1])
	require.Equal(t, "boolean", usageLogInsertArgTypes[base+5])
	require.Equal(t, false, prepared.args[base+5])
	require.Equal(t, "boolean", usageLogInsertArgTypes[base+6])
	require.Equal(t, true, prepared.args[base+6])

	absent := prepareUsageLogInsert(&service.UsageLog{UserID: 1, APIKeyID: 2, RequestID: "client:absent", Model: "gpt-5", CreatedAt: time.Now().UTC()})
	for offset := 0; offset < 5; offset++ {
		switch v := absent.args[base+offset].(type) {
		case sql.NullString:
			require.False(t, v.Valid, "offset %d must be NULL", offset)
		case sql.NullBool:
			require.False(t, v.Valid, "offset %d must be NULL (three-state mismatch)", offset)
		default:
			t.Fatalf("unexpected arg type %T at offset %d", v, offset)
		}
	}
	require.Equal(t, false, absent.args[base+5], "absent native_compaction_v2 must default to false")
	require.Equal(t, false, absent.args[base+6], "absent long_context_billing_applied must default to false")
}

func TestNormalizeUsageLogRequestID(t *testing.T) {
	t.Parallel()

	t.Run("normal and exact-width IDs pass through verbatim after trim", func(t *testing.T) {
		require.Equal(t, "", normalizeUsageLogRequestID("   \t\n ", 64))
		require.Equal(t, "req-123", normalizeUsageLogRequestID("  req-123  ", 64))

		exactASCII := strings.Repeat("a", 64)
		require.Equal(t, exactASCII, normalizeUsageLogRequestID(exactASCII, 64))
		require.Equal(t, exactASCII, normalizeUsageLogRequestID("  "+exactASCII+"  ", 64))

		exactUTF8 := strings.Repeat("中", 64)
		require.Equal(t, exactUTF8, normalizeUsageLogRequestID(exactUTF8, 64))
	})

	t.Run("overlong ASCII IDs are deterministically bounded without prefix collision", func(t *testing.T) {
		sharedPrefix := strings.Repeat("magpie-upstream-request-", 3) // 72 chars (> 50-char shared prefix)
		id1 := sharedPrefix + "suffix-alpha-001"
		id2 := sharedPrefix + "suffix-alpha-002"

		got1 := normalizeUsageLogRequestID(id1, 64)
		got1Again := normalizeUsageLogRequestID("  "+id1+"\n", 64)
		got2 := normalizeUsageLogRequestID(id2, 64)

		require.Equal(t, 64, utf8.RuneCountInString(got1))
		require.Equal(t, 64, utf8.RuneCountInString(got2))
		require.Equal(t, got1, got1Again, "normalization must be deterministic across retries and whitespace")
		require.Equal(t, got1, normalizeUsageLogRequestID(got1, 64), "normalization must be idempotent")
		require.NotEqual(t, got1, got2, "distinct long IDs sharing a >50-char prefix must not collide")
		require.True(t, strings.HasPrefix(got1, sharedPrefix[:47]+":"))
		require.Len(t, strings.Split(got1, ":")[1], 16)
	})

	t.Run("overlong multi-byte UTF-8 IDs respect rune boundary and avoid collision", func(t *testing.T) {
		sharedPrefix := strings.Repeat("请求标识", 13) // 52 runes (> 50-rune shared prefix)
		id1 := sharedPrefix + "尾部序号一二三四五六七八九十零一二"
		id2 := sharedPrefix + "尾部序号一二三四五六七八九十零二三"

		got1 := normalizeUsageLogRequestID(id1, 64)
		got2 := normalizeUsageLogRequestID(id2, 64)

		require.True(t, utf8.ValidString(got1))
		require.True(t, utf8.ValidString(got2))
		require.Equal(t, 64, utf8.RuneCountInString(got1))
		require.Equal(t, 64, utf8.RuneCountInString(got2))
		require.NotEqual(t, got1, got2)
		require.Equal(t, got1, normalizeUsageLogRequestID(id1, 64))
		require.Equal(t, got1, normalizeUsageLogRequestID(got1, 64))
	})

	t.Run("upstream_request_id and upstream_billing_request_id widths", func(t *testing.T) {
		longUpstream := strings.Repeat("up-", 60) // 180 runes > 128
		gotUpstream := normalizeUsageLogRequestID(longUpstream, usageLogUpstreamRequestIDMaxRunes)
		require.Equal(t, 128, utf8.RuneCountInString(gotUpstream))
		require.Equal(t, gotUpstream, normalizeUsageLogRequestID(longUpstream, usageLogUpstreamRequestIDMaxRunes))

		longBilling := strings.Repeat("bill-", 55) // 275 runes > 200
		gotBilling := normalizeUsageLogRequestID(longBilling, usageUpstreamAttemptBillingRequestIDMaxRunes)
		require.Equal(t, 200, utf8.RuneCountInString(gotBilling))
		require.Equal(t, gotBilling, normalizeUsageLogRequestID(longBilling, usageUpstreamAttemptBillingRequestIDMaxRunes))
	})
}

func TestUsageLogPrepareAndInsert_BoundsOverlongRequestIDsAcrossPaths(t *testing.T) {
	t.Parallel()

	rawReqID := "client:" + strings.Repeat("magpie-trace-id-", 6) + "tail-1" // > 64 runes
	rawUpstreamReqID := "magpie-x-req-" + strings.Repeat("u", 160)           // > 128 runes
	rawBillingReqID := "magpie-bill-" + strings.Repeat("b", 220)             // > 200 runes

	wantReqID := normalizeUsageLogRequestID(rawReqID, usageLogRequestIDMaxRunes)
	wantUpstreamReqID := normalizeUsageLogRequestID(rawUpstreamReqID, usageLogUpstreamRequestIDMaxRunes)
	wantBillingReqID := normalizeUsageLogRequestID(rawBillingReqID, usageUpstreamAttemptBillingRequestIDMaxRunes)

	require.Equal(t, 64, utf8.RuneCountInString(wantReqID))
	require.Equal(t, 128, utf8.RuneCountInString(wantUpstreamReqID))
	require.Equal(t, 200, utf8.RuneCountInString(wantBillingReqID))

	t.Run("prepareUsageLogInsert bounds request_id and upstream_request_id", func(t *testing.T) {
		up := rawUpstreamReqID
		log := &service.UsageLog{
			UserID:    1,
			APIKeyID:  2,
			AccountID: 3,
			RequestID: rawReqID,
			Model:     "gpt-5",
			UsageAuditFields: service.UsageAuditFields{
				UpstreamRequestID: &up,
			},
			CreatedAt: time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC),
		}

		prepared := prepareUsageLogInsert(log)
		require.Equal(t, wantReqID, log.RequestID)
		require.Equal(t, wantReqID, prepared.requestID)
		require.Equal(t, wantReqID, prepared.args[3])

		require.NotNil(t, log.UpstreamRequestID)
		require.Equal(t, wantUpstreamReqID, *log.UpstreamRequestID)
		upArg, ok := usageLogInputArg(t, prepared, "upstream_request_id").(sql.NullString)
		require.True(t, ok)
		require.True(t, upArg.Valid)
		require.Equal(t, wantUpstreamReqID, upArg.String)

		// Batch & best-effort insert queries carry the exact normalized IDs.
		batchKey := usageLogBatchKey(prepared.requestID, log.APIKeyID)
		_, batchArgs := buildUsageLogBatchInsertQuery([]string{batchKey}, map[string]usageLogInsertPrepared{batchKey: prepared})
		require.Equal(t, wantReqID, batchArgs[4]) // +1 for input_idx at index 0
		_, bestEffortArgs := buildUsageLogBestEffortInsertQuery([]usageLogInsertPrepared{prepared})
		require.Equal(t, wantReqID, bestEffortArgs[3])
	})

	t.Run("createWithAttempts writes identical normalized request_id to usage_logs and usage_upstream_attempts", func(t *testing.T) {
		up := rawUpstreamReqID
		createdAt := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
		log := &service.UsageLog{
			UserID:    10,
			APIKeyID:  20,
			AccountID: 30,
			RequestID: rawReqID,
			Model:     "claude-sonnet-4",
			UsageAuditFields: service.UsageAuditFields{
				UpstreamRequestID: &up,
			},
			InputTokens:  100,
			OutputTokens: 50,
			CreatedAt:    createdAt,
			UpstreamAttempts: []service.UsageUpstreamAttempt{
				{
					AttemptNo:                1,
					RequestID:                "", // empty attempt ID inherits normalized log.RequestID
					AccountID:                30,
					UpstreamModel:            "claude-sonnet-4",
					InputTokens:              100,
					UpstreamBillingRequestID: rawBillingReqID,
					CompletedAt:              createdAt,
					CreatedAt:                createdAt,
				},
				{
					AttemptNo:                2,
					RequestID:                rawReqID, // pre-populated raw overlong ID (e.g. from EnsureFinalUsageUpstreamAttempt)
					AccountID:                31,
					UpstreamModel:            "claude-sonnet-4",
					InputTokens:              100,
					OutputTokens:             50,
					UpstreamBillingRequestID: rawBillingReqID,
					CompletedAt:              createdAt,
					CreatedAt:                createdAt,
				},
			},
		}

		// Compute expected prepared args on a clone first.
		clone := *log
		cloneUp := rawUpstreamReqID
		clone.UpstreamRequestID = &cloneUp
		clone.UpstreamAttempts = nil
		expectedPrepared := prepareUsageLogInsert(&clone)
		expectedUsageArgs := anySliceToDriverValues(expectedPrepared.args)

		var captured []string
		db, mock := newUsageLogSQLCapturingMock(t, &captured)
		repo := &usageLogRepository{sql: db}

		mock.ExpectQuery("INSERT INTO usage_logs").
			WithArgs(expectedUsageArgs...).
			WillReturnRows(sqlmock.NewRows([]string{"id", "created_at"}).AddRow(int64(99), createdAt))

		for idx := 0; idx < 2; idx++ {
			attempt := log.UpstreamAttempts[idx]
			mock.ExpectExec("INSERT INTO usage_upstream_attempts").
				WithArgs(
					int64(99), wantReqID, attempt.AttemptNo, attempt.AccountID, attempt.ChannelID,
					attempt.UpstreamModel, attempt.ServiceTier, attempt.InputTokens, attempt.OutputTokens,
					attempt.CacheReadTokens, attempt.CacheCreationTokens, attempt.CacheCreation5mTokens, attempt.CacheCreation1hTokens,
					attempt.RequestCount, attempt.ImageCount, attempt.VideoSeconds, attempt.UpstreamCostMultiplier,
					attempt.UpstreamMultiplierChangeID, sql.NullString{},
					attempt.UpstreamMultiplierEffectiveAt, attempt.AccountFinanceProfileID,
					attempt.Billable, attempt.BillingObservedAt, attempt.UpstreamActualCharge, attempt.UpstreamActualChargeUSD,
					attempt.UpstreamStandardCharge, sql.NullString{}, sql.NullString{},
					sql.NullString{String: wantBillingReqID, Valid: true}, []byte("null"), createdAt, createdAt,
				).
				WillReturnResult(sqlmock.NewResult(0, 1))
		}

		inserted, err := repo.createWithAttempts(context.Background(), db, log)
		require.NoError(t, err)
		require.True(t, inserted)
		require.Equal(t, wantReqID, log.RequestID)
		require.Equal(t, wantReqID, log.UpstreamAttempts[0].RequestID)
		require.Equal(t, wantReqID, log.UpstreamAttempts[1].RequestID)
		require.Equal(t, wantBillingReqID, log.UpstreamAttempts[0].UpstreamBillingRequestID)
		require.Equal(t, wantBillingReqID, log.UpstreamAttempts[1].UpstreamBillingRequestID)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("createSingle conflict fallback selects by normalized request_id", func(t *testing.T) {
		createdAt := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
		log := &service.UsageLog{
			UserID:    10,
			APIKeyID:  20,
			AccountID: 30,
			RequestID: rawReqID,
			Model:     "gpt-5",
			CreatedAt: createdAt,
		}
		clone := *log
		expectedUsageArgs := anySliceToDriverValues(prepareUsageLogInsert(&clone).args)

		var captured []string
		db, mock := newUsageLogSQLCapturingMock(t, &captured)
		repo := &usageLogRepository{sql: db}

		mock.ExpectQuery("INSERT INTO usage_logs").
			WithArgs(expectedUsageArgs...).
			WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery("SELECT id, created_at FROM usage_logs WHERE request_id = \\$1 AND api_key_id = \\$2").
			WithArgs(wantReqID, int64(20)).
			WillReturnRows(sqlmock.NewRows([]string{"id", "created_at"}).AddRow(int64(77), createdAt))

		inserted, err := repo.createSingle(context.Background(), db, log)
		require.NoError(t, err)
		require.False(t, inserted)
		require.Equal(t, int64(77), log.ID)
		require.Equal(t, wantReqID, log.RequestID)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestUsageLogAuditFilters_NormalizesOverlongUpstreamRequestID(t *testing.T) {
	t.Parallel()

	rawOverlong := "  magpie-upstream-req-" + strings.Repeat("u", 160) + "  " // > 128 runes
	wantStored := normalizeUsageLogRequestID(rawOverlong, usageLogUpstreamRequestIDMaxRunes)
	require.Equal(t, usageLogUpstreamRequestIDMaxRunes, utf8.RuneCountInString(wantStored))

	// Confirm the filter key equals the exact value persisted by prepareUsageLogInsert.
	up := rawOverlong
	prepared := prepareUsageLogInsert(&service.UsageLog{
		UserID:    1,
		APIKeyID:  2,
		AccountID: 3,
		RequestID: "req-1",
		Model:     "gpt-5",
		UsageAuditFields: service.UsageAuditFields{
			UpstreamRequestID: &up,
		},
		CreatedAt: time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC),
	})
	upArg, ok := usageLogInputArg(t, prepared, "upstream_request_id").(sql.NullString)
	require.True(t, ok)
	require.True(t, upArg.Valid)
	require.Equal(t, wantStored, upArg.String)

	t.Run("appendUsageLogAuditWhereConditions normalizes overlong upstream_request_id", func(t *testing.T) {
		conditions, args := appendUsageLogAuditWhereConditions(nil, nil, UsageLogFilters{
			UpstreamRequestID: rawOverlong,
		})
		require.Equal(t, []string{"upstream_request_id = $1"}, conditions)
		require.Equal(t, []any{wantStored}, args)

		// Short values pass through trimmed verbatim.
		shortConds, shortArgs := appendUsageLogAuditWhereConditions(nil, nil, UsageLogFilters{
			UpstreamRequestID: "  req_short_123  ",
		})
		require.Equal(t, []string{"upstream_request_id = $1"}, shortConds)
		require.Equal(t, []any{"req_short_123"}, shortArgs)

		// Blank values add no filter condition.
		emptyConds, emptyArgs := appendUsageLogAuditWhereConditions(nil, nil, UsageLogFilters{
			UpstreamRequestID: "   \t  ",
		})
		require.Empty(t, emptyConds)
		require.Empty(t, emptyArgs)
	})

	t.Run("ListWithFilters and GetStatsWithFilters bind normalized 128-rune upstream_request_id", func(t *testing.T) {
		var captured []string
		db, mock := newUsageLogSQLCapturingMock(t, &captured)
		repo := &usageLogRepository{sql: db}

		mock.ExpectQuery("SELECT COUNT").
			WithArgs(wantStored).
			WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(int64(0)))
		mock.ExpectQuery("SELECT").
			WithArgs(wantStored, 20, 0).
			WillReturnRows(sqlmock.NewRows([]string{"id"}))

		logs, page, err := repo.ListWithFilters(
			context.Background(),
			pagination.PaginationParams{Page: 1, PageSize: 20},
			UsageLogFilters{UpstreamRequestID: rawOverlong},
		)
		require.NoError(t, err)
		require.Empty(t, logs)
		require.NotNil(t, page)
		require.Equal(t, int64(0), page.Total)

		mock.ExpectQuery("SELECT").
			WithArgs(wantStored).
			WillReturnRows(sqlmock.NewRows([]string{
				"total_requests", "total_input_tokens", "total_output_tokens",
				"total_cache_tokens", "total_cache_creation_tokens", "total_cache_read_tokens",
				"total_cost", "total_actual_cost", "total_account_cost", "avg_duration_ms",
			}).AddRow(int64(1), int64(10), int64(5), int64(0), int64(0), int64(0), 0.1, 0.1, 0.1, 50.0))
		// GetStatsWithFilters also runs 3 best-effort endpoint breakdown queries.
		for range 3 {
			mock.ExpectQuery("SELECT").
				WillReturnRows(sqlmock.NewRows([]string{"endpoint", "requests", "total_tokens", "cost", "actual_cost"}))
		}

		stats, err := repo.GetStatsWithFilters(
			context.Background(),
			UsageLogFilters{UpstreamRequestID: rawOverlong},
		)
		require.NoError(t, err)
		require.NotNil(t, stats)
		require.Equal(t, int64(1), stats.TotalRequests)

		require.GreaterOrEqual(t, len(captured), 3)
		for _, q := range captured[:3] {
			require.Contains(t, q, "upstream_request_id = $1")
		}
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

// Resolve by the INSERT input column rather than a tail offset: audit fields
// can be followed by new internal columns that aren't in usageLogSelectColumns.
func usageLogInputArg(t *testing.T, prepared usageLogInsertPrepared, name string) any {
	t.Helper()
	query, args := buildUsageLogBestEffortInsertQuery([]usageLogInsertPrepared{prepared})
	_, input, ok := strings.Cut(query, "WITH input (")
	require.True(t, ok)
	columns, _, ok := strings.Cut(input, ")")
	require.True(t, ok)
	names := strings.Split(columns, ",")
	require.Len(t, args, len(names))
	for i, column := range names {
		if strings.TrimSpace(column) == name {
			return args[i]
		}
	}
	t.Fatalf("missing usage log input column %q", name)
	return nil
}
