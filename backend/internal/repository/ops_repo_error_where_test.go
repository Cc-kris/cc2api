package repository

import (
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestBuildOpsErrorLogsWhere_QueryUsesQualifiedColumns(t *testing.T) {
	filter := &service.OpsErrorLogFilter{
		Query: "ACCESS_DENIED",
	}

	where, args := buildOpsErrorLogsWhere(filter)
	if where == "" {
		t.Fatalf("where should not be empty")
	}
	if len(args) != 1 {
		t.Fatalf("args len = %d, want 1", len(args))
	}
	if !strings.Contains(where, "e.request_id ILIKE $") {
		t.Fatalf("where should include qualified request_id condition: %s", where)
	}
	if !strings.Contains(where, "e.client_request_id ILIKE $") {
		t.Fatalf("where should include qualified client_request_id condition: %s", where)
	}
	if !strings.Contains(where, "e.error_message ILIKE $") {
		t.Fatalf("where should include qualified error_message condition: %s", where)
	}
}

func TestBuildOpsErrorLogsWhere_UserQueryUsesExistsSubquery(t *testing.T) {
	filter := &service.OpsErrorLogFilter{
		UserQuery: "admin@",
	}

	where, args := buildOpsErrorLogsWhere(filter)
	if where == "" {
		t.Fatalf("where should not be empty")
	}
	if len(args) != 1 {
		t.Fatalf("args len = %d, want 1", len(args))
	}
	if !strings.Contains(where, "EXISTS (SELECT 1 FROM users u WHERE u.id = COALESCE(e.user_id, (SELECT ak.user_id FROM api_keys ak WHERE ak.id = e.api_key_id)) AND u.email ILIKE $") {
		t.Fatalf("where should include EXISTS user email condition: %s", where)
	}
}

func TestBuildOpsErrorLogsWhere_SemanticFiltersDoNotAddGenericClientStatus(t *testing.T) {
	where, _ := buildOpsErrorLogsWhere(&service.OpsErrorLogFilter{Category: "upstream_error", View: "all"})
	if strings.Contains(where, "COALESCE(e.status_code, 0) >= 400") {
		t.Fatalf("category drill-down should not add generic client status filter: %s", where)
	}
	if !strings.Contains(where, "e.error_owner = 'provider'") {
		t.Fatalf("upstream category condition missing: %s", where)
	}
	if strings.Contains(where, " COALESCE(error_message") || strings.Contains(where, " error_owner =") {
		t.Fatalf("semantic drill-down condition should qualify ops_error_logs columns: %s", where)
	}

	impact := true
	where, _ = buildOpsErrorLogsWhere(&service.OpsErrorLogFilter{ImpactPlatformSLA: &impact, View: "all"})
	if strings.Count(where, "COALESCE(NULLIF(e.upstream_status_code, 0), e.status_code, 0) >= 400") > 1 {
		t.Fatalf("SLA drill-down should not duplicate generic client status filter: %s", where)
	}
	if !strings.Contains(where, "COALESCE(NULLIF(e.upstream_status_code, 0), e.status_code, 0) >= 400") {
		t.Fatalf("SLA condition should still enforce effective status: %s", where)
	}
}

func TestOpsErrorReasonCaseExprForUsesQualifiedColumns(t *testing.T) {
	expr := opsErrorReasonCaseExprFor("e")
	for _, want := range []string{
		"e.error_message",
		"e.upstream_error_message",
		"e.upstream_error_detail",
		"e.error_owner",
		"e.error_phase",
		"e.is_business_limited",
	} {
		if !strings.Contains(expr, want) {
			t.Fatalf("reason expression should include %s: %s", want, expr)
		}
	}
	for _, bad := range []string{
		"COALESCE(error_message",
		" COALESCE(is_business_limited",
		" WHEN error_owner",
		" AND error_phase",
	} {
		if strings.Contains(expr, bad) {
			t.Fatalf("reason expression should not contain unqualified %q: %s", bad, expr)
		}
	}
}

func TestBuildOpsAlertEventsWhereIncludesModelDimension(t *testing.T) {
	filter := &service.OpsAlertEventFilter{Platform: "openai", Model: "gpt-5.5"}
	where, args := buildOpsAlertEventsWhere(filter)
	if len(args) != 2 {
		t.Fatalf("args len = %d, want 2", len(args))
	}
	if !strings.Contains(where, "(dimensions->>'platform') = $") {
		t.Fatalf("where should include platform dimension: %s", where)
	}
	if !strings.Contains(where, "(dimensions->>'model') = $") {
		t.Fatalf("where should include model dimension: %s", where)
	}
}

func TestBuildOpsErrorLogsWhere_ClientFailedIndependentOfEffectiveResult(t *testing.T) {
	const client = "COALESCE(e.status_code, 0)"
	const effective = "COALESCE(NULLIF(e.upstream_status_code, 0), e.status_code, 0)"
	for _, result := range []string{"final_failed", "recovered", "unknown", "client_aborted"} {
		where, args := buildOpsErrorLogsWhere(&service.OpsErrorLogFilter{ErrorResult: result, View: "all"})
		require.Equal(t, []any{result}, args)
		require.Contains(t, where, "COALESCE(e.is_count_tokens, false) = false")
		require.Contains(t, where, effective+" AS effective_status_code")
		require.Contains(t, where, unifiedVisibleResultSQL()+" = $1")
		require.NotContains(t, where, client+" >= 400")
	}
	for _, f := range []*service.OpsErrorLogFilter{nil, {ErrorResult: "invalid"}} {
		where, _ := buildOpsErrorLogsWhere(f)
		require.Contains(t, where, client+" >= 400")
	}
	for failed, predicate := range map[bool]string{true: ">= 400", false: "< 400"} {
		filter := &service.OpsErrorLogFilter{ClientFailed: &failed, View: "all"}
		where, _ := buildOpsErrorLogsWhere(filter)
		require.Contains(t, where, client+" "+predicate)
		require.NotContains(t, where, "upstream_status_code")
		filter.ErrorResult = "final_failed"
		where, _ = buildOpsErrorLogsWhere(filter)
		require.Contains(t, where, client+" "+predicate)
		require.Contains(t, where, "WHEN effective_status_code >= 400 THEN 'final_failed'")
	}
	f := &service.OpsErrorLogFilter{StatusCodes: []int{503}, SortBy: "status_code", View: "all"}
	where, _ := buildOpsErrorLogsWhere(f)
	require.Contains(t, where, effective+" = ANY($1)")
	require.Contains(t, opsErrorLogsOrderBy(f), effective)
	f.UserScoped = true
	require.NotContains(t, opsErrorLogsOrderBy(f), "upstream_status_code")
}
