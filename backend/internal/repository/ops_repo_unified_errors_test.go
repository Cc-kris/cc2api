package repository

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestUnifiedErrorSQLClassificationKeepsSpecialCasesAligned(t *testing.T) {
	categorySQL := unifiedErrorCategorySQL()
	subcategorySQL := unifiedErrorSubcategorySQL()
	for name, sql := range map[string]string{
		"category":    categorySQL,
		"subcategory": subcategorySQL,
	} {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(sql, "codex image channels require https responses transport") {
				t.Fatalf("%s SQL does not contain image WS-to-HTTP fallback rule", name)
			}
			if !strings.Contains(sql, "upstream_status_code > 0") {
				t.Fatalf("%s SQL does not use positive upstream status evidence", name)
			}
		})
	}
	if !strings.Contains(unifiedClientSubcategorySQL(), "api_key_quota_exhausted") {
		t.Fatal("client SQL does not prioritize API key quota exhaustion")
	}
}

// Only temporary tables, on one connection. No application data or sequences.
func TestUnifiedErrorClassificationPostgres(t *testing.T) {
	dsn := os.Getenv("OPS_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("requires a local PostgreSQL test database")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	exec := func(query string) {
		t.Helper()
		_, err := db.ExecContext(ctx, query)
		require.NoError(t, err)
	}
	exec(`SET search_path TO pg_temp;
CREATE TEMP TABLE accounts (id bigint, name text);
CREATE TEMP TABLE groups (id bigint, name text);
CREATE TEMP TABLE api_keys (id bigint, user_id bigint, name text, key text);
CREATE TEMP TABLE users (id bigint, email text);
CREATE TEMP TABLE ops_ai_analysis_tasks (source_type text, filters jsonb, status text, created_at timestamptz);
CREATE TEMP TABLE ops_error_logs (
 id bigint, created_at timestamptz DEFAULT '2026-01-01 00:00Z', error_phase text DEFAULT 'upstream',
 error_type text DEFAULT 'error', error_owner text DEFAULT 'provider', error_source text, severity text DEFAULT 'P1',
 status_code int DEFAULT 200, upstream_status_code int DEFAULT 503, error_message text, error_body text,
 upstream_error_message text, upstream_error_detail text, upstream_errors jsonb, is_count_tokens boolean DEFAULT false,
 platform text DEFAULT 'openai', model text DEFAULT 'model-a', group_id bigint DEFAULT 8,
 request_id text, client_request_id text, request_path text, inbound_endpoint text, upstream_endpoint text,
 requested_model text, upstream_model text, request_type int, auth_latency_ms bigint, routing_latency_ms bigint,
 upstream_latency_ms bigint, response_latency_ms bigint, time_to_first_token_ms bigint, duration_ms int,
 user_id bigint, api_key_id bigint, account_id bigint, client_ip inet, api_key_prefix text, user_agent text,
 stream boolean DEFAULT false, resolved boolean, resolved_at timestamptz, resolved_by_user_id bigint,
 is_business_limited boolean DEFAULT false);
INSERT INTO ops_error_logs (id,error_phase,error_owner,error_message,status_code,upstream_status_code) VALUES
 (1,'upstream','provider','incomplete body',200,503),
 (2,'upstream','provider','incomplete_body',200,503),
 (3,'upstream','provider','incompleteXbody',200,503),
 (4,'request','client','context canceled',499,NULL),
 (5,'upstream','provider','context canceled',503,NULL),
 (6,'request','client','unexpected EOF',0,NULL),
 (7,'request','client','client disconnected',502,200),
 (8,'upstream','provider','other',502,200),
 (9,'upstream','provider','other',0,NULL),
 (10,'account_auth','provider','incomplete body',401,0),
 (11,'request','client','image generation is not enabled for this group: context canceled',403,NULL);
INSERT INTO ops_error_logs (id,is_count_tokens) VALUES (12,true);
INSERT INTO ops_error_logs (id,error_body) VALUES (13,'request body is incomplete');
INSERT INTO ops_error_logs (id,upstream_error_detail) VALUES (14,'INCOMPLETE_BODY');
INSERT INTO ops_error_logs (id,error_message,upstream_status_code) VALUES
 (15,'Codex image channels require HTTPS Responses transport: websocket_transport_unsupported incomplete body',426);
INSERT INTO ops_error_logs (id,error_phase,error_source,error_message) VALUES (16,'request','client_request','connection reset');`)
	repo := &opsRepository{db: db}
	svc := service.NewOpsService(repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	for result, want := range map[string][]int64{
		"client_aborted": {1, 2, 4, 6, 7, 13, 14, 16},
		"final_failed":   {3, 5, 10, 11},
		"recovered":      {8},
		"unknown":        {9},
	} {
		t.Run(result, func(t *testing.T) {
			list, err := repo.ListUnifiedErrors(ctx, &service.OpsUnifiedErrorListFilter{ErrorResults: []string{result}})
			require.NoError(t, err)
			require.Equal(t, len(want), list.Total)
			var unifiedIDs, ordinaryIDs []int64
			subcategories := make(map[int64]string)
			for _, item := range list.Items {
				unifiedIDs = append(unifiedIDs, item.ID)
				subcategories[item.ID] = item.ErrorSubcategory
				detail, err := svc.GetUnifiedErrorDetail(ctx, item.ID)
				require.NoError(t, err)
				require.Equal(t, result, item.ErrorResult)
				require.Equal(t, result, detail.Conclusion.ErrorResult)
				require.Equal(t, item.ErrorCategory, detail.Classification.ErrorCategory)
				require.Equal(t, item.ErrorSubcategory, detail.Classification.ErrorSubcategory)
				require.Equal(t, result == "client_aborted", item.ErrorSubcategory == service.OpsClientErrorSubcategoryDisconnect)
			}
			require.ElementsMatch(t, want, unifiedIDs)
			ordinary, err := repo.ListErrorLogs(ctx, &service.OpsErrorLogFilter{View: "all", ErrorResult: result})
			require.NoError(t, err)
			require.Equal(t, len(want), ordinary.Total)
			for _, item := range ordinary.Errors {
				ordinaryIDs = append(ordinaryIDs, item.ID)
				require.Equal(t, subcategories[item.ID], item.ErrorSubcategory)
				require.Equal(t, result == "client_aborted", item.ErrorSubcategory == service.OpsClientErrorSubcategoryDisconnect)
			}
			require.ElementsMatch(t, want, ordinaryIDs)
		})
	}
	t.Run("incident categories beyond list cap", func(t *testing.T) {
		exec(`TRUNCATE pg_temp.ops_error_logs;
INSERT INTO ops_error_logs (id) SELECT generate_series(1,501);
INSERT INTO ops_error_logs (id,is_count_tokens) VALUES (502,true);
INSERT INTO ops_error_logs (id,upstream_status_code) VALUES (503,429),(504,200);
INSERT INTO ops_error_logs (id,error_message) VALUES (505,'incomplete body');
INSERT INTO ops_error_logs (id,model) VALUES (506,'model-ab');
INSERT INTO ops_error_logs (id,platform) VALUES (507,'other');
INSERT INTO ops_error_logs (id,group_id) VALUES (508,9);
INSERT INTO ops_error_logs (id,created_at) VALUES (509,'2026-01-01 01:00Z');`)
		start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		groupID := int64(8)
		counts, err := repo.CountIncidentErrorCategories(ctx, &service.OpsDashboardFilter{
			StartTime: start, EndTime: start.Add(time.Hour), Platform: "openai", Model: "model-a", GroupID: &groupID,
		})
		require.NoError(t, err)
		require.Equal(t, map[string]int64{"upstream": 501, "rate_limit": 1}, counts)
	})
}
