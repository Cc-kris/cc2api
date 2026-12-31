package repository

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

// Set OPS_TEST_POSTGRES_DSN to a local migrated test database. All writes go
// to temporary tables on one connection; no production sequences are used.
func TestEffectiveMetricsPostgres(t *testing.T) {
	dsn := os.Getenv("OPS_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("requires a local PostgreSQL test database")
	}
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	exec := func(q string) { t.Helper(); _, err := db.ExecContext(ctx, q); require.NoError(t, err) }
	exec(`SET search_path TO pg_temp; SET TIME ZONE 'UTC';
 CREATE TEMP TABLE ops_metrics_hourly (LIKE public.ops_metrics_hourly INCLUDING INDEXES);
 CREATE TEMP TABLE ops_metrics_daily (LIKE public.ops_metrics_daily INCLUDING INDEXES);
 CREATE TEMP TABLE usage_logs AS SELECT * FROM public.usage_logs WITH NO DATA;
 ALTER TABLE usage_logs ALTER COLUMN id SET NOT NULL;
 ALTER TABLE usage_logs ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY, ADD UNIQUE(request_id,api_key_id);
 CREATE TEMP TABLE accounts (id bigint,platform text,name text);
 CREATE TEMP TABLE groups (id bigint,platform text,name text);
 CREATE TEMP TABLE ops_error_logs AS SELECT * FROM public.ops_error_logs WITH NO DATA;`)
	for _, table := range []string{"ops_metrics_hourly", "ops_metrics_daily"} {
		exec(`ALTER TABLE ` + table + ` ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY, ALTER COLUMN created_at SET DEFAULT now()`)
	}
	migration, err := os.ReadFile("../../migrations/369_ops_metric_version.sql")
	require.NoError(t, err)
	exec(string(migration))
	exec(string(migration))
	exec(`INSERT INTO groups VALUES (1,'openai','test');
 INSERT INTO usage_logs(created_at,group_id,api_key_id,request_id,input_tokens,output_tokens,cache_creation_tokens,cache_read_tokens,duration_ms,first_token_ms)
 SELECT '2025-01-01 00:01Z',1,k,r,10,2,0,0,100,5 FROM (VALUES(2,'upstream-id'),(1,'local:y'),(1,'z')) s(k,r);
 UPDATE usage_logs SET ops_request_id='x' WHERE request_id='upstream-id';
 INSERT INTO accounts(id,platform,name) VALUES(91,'openai','no group');
 UPDATE usage_logs SET group_id=NULL,account_id=91 WHERE api_key_id=2;
 INSERT INTO ops_error_logs(created_at,platform,group_id,api_key_id,request_id,client_request_id,status_code,upstream_status_code,error_owner,is_business_limited,is_count_tokens)
 SELECT '2025-01-01 00:01Z','openai',1,1,r,c,wire,up,owner,false,probe FROM (VALUES
 ('req','x',200,503,'provider',false), ('y','',200,429,'provider',false), ('z','',503,0,'platform',false), ('other','',400,NULL,'client',false), ('excluded','',200,503,'provider',true)) s(r,c,wire,up,owner,probe);`)
	repo := &opsRepository{db: db}
	start := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	// Neither the upstream billing ID nor the local response ID is the logical ID.
	groupID := int64(1)
	log := &service.UsageLog{CreatedAt: start.Add(time.Minute), APIKeyID: 1, GroupID: &groupID, RequestID: "upstream-id", OpsRequestID: "x", Model: "m", InputTokens: 10, OutputTokens: 2}
	usage := &usageLogRepository{}
	for _, want := range []bool{true, false} {
		inserted, err := usage.createSingle(ctx, db, log)
		require.NoError(t, err)
		require.Equal(t, want, inserted)
	}
	f := &service.OpsDashboardFilter{StartTime: start, EndTime: end}
	check := func() {
		t.Helper()
		o, err := repo.GetDashboardOverview(ctx, f)
		require.NoError(t, err)
		require.EqualValues(t, 1, o.SuccessCount)
		require.EqualValues(t, 4, o.ErrorCountTotal)
		require.EqualValues(t, 2, o.ErrorCountSLA)
		require.EqualValues(t, 5, o.RequestCountTotal)
		require.EqualValues(t, 48, o.TokenConsumed)
	}
	check()
	trend, err := repo.GetThroughputTrend(ctx, f, 3600)
	require.NoError(t, err)
	require.Len(t, trend.Points, 1)
	require.EqualValues(t, 5, trend.Points[0].RequestCount)
	traffic, err := repo.GetRealtimeTrafficSummary(ctx, f)
	require.NoError(t, err)
	require.InDelta(t, 0.1, traffic.QPS.Peak, 0.001)
	errorTrend, err := repo.GetErrorTrend(ctx, f, 3600)
	require.NoError(t, err)
	require.Len(t, errorTrend.Points, 1)
	require.EqualValues(t, 4, errorTrend.Points[0].ErrorCountTotal)
	require.EqualValues(t, 2, errorTrend.Points[0].ErrorCountSLA)
	require.NoError(t, repo.UpsertHourlyMetrics(ctx, start, end))
	// The no-group success belongs to its account's platform exactly once.
	var platformSuccess int64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT success_count FROM ops_metrics_hourly WHERE platform='openai' AND group_id IS NULL`).Scan(&platformSuccess))
	require.EqualValues(t, 1, platformSuccess)
	f.Platform = "openai"
	check()
	f.Platform = ""
	require.NoError(t, repo.UpsertDailyMetrics(ctx, start, start.Add(24*time.Hour)))
	for _, table := range []string{"ops_metrics_hourly", "ops_metrics_daily"} {
		var n int
		require.NoError(t, db.QueryRow(`SELECT count(*) FROM `+table+` WHERE platform IS NULL AND group_id IS NULL AND success_count=1 AND error_count_total=4 AND error_count_sla=2 AND metric_version=2`).Scan(&n))
		require.Equal(t, 1, n)
	}
	f.QueryMode = service.OpsQueryModePreagg
	check()
	exec(`UPDATE pg_temp.ops_metrics_hourly SET computed_at=computed_at+interval '1 second',success_count=999`)
	check()
	require.NoError(t, repo.UpsertDailyMetrics(ctx, start, start.Add(24*time.Hour)))
	var v int
	require.NoError(t, db.QueryRow(`SELECT MAX(metric_version) FROM ops_metrics_daily`).Scan(&v))
	require.Equal(t, 1, v)
	exec(`UPDATE pg_temp.ops_metrics_hourly SET metric_version=1,success_count=999`)
	check()
	require.NoError(t, repo.UpsertHourlyMetrics(ctx, start, end))
	check()

	exec(`CREATE TEMP TABLE api_keys(id bigint,key text,user_id bigint,name text);
 CREATE TEMP TABLE users(id bigint,email text);
 CREATE TEMP TABLE ops_ai_analysis_tasks(status text,source_type text,filters jsonb,created_at timestamptz);
 INSERT INTO ops_error_logs(created_at,platform,request_id,status_code,upstream_status_code,is_count_tokens) VALUES('2025-01-01 00:02Z','openai','reverse',502,200,false);
 UPDATE pg_temp.ops_error_logs SET id=CASE request_id WHEN 'req' THEN 1 WHEN 'y' THEN 2 WHEN 'z' THEN 3 WHEN 'other' THEN 4 WHEN 'reverse' THEN 5 ELSE 6 END,error_phase='upstream',error_type='upstream_error',severity='P2';`)
	for result, want := range map[string]int{"final_failed": 4, "recovered": 1} {
		list, err := repo.ListUnifiedErrors(ctx, &service.OpsUnifiedErrorListFilter{ErrorResults: []string{result}})
		require.NoError(t, err)
		require.EqualValues(t, want, list.Total)
		require.Len(t, list.Items, want)
		for _, row := range list.Items {
			require.Equal(t, result, row.ErrorResult)
		}
	}

	// A platform bucket must include ungrouped accounts even when another group
	// produces a non-empty bucket (and therefore no missing-bucket fallback).
	exec(`INSERT INTO usage_logs(created_at,group_id,account_id,api_key_id,request_id,input_tokens,output_tokens,cache_creation_tokens,cache_read_tokens)
 SELECT '2025-01-01 01:01Z',g,91,2,r,10,2,0,0 FROM (VALUES(1,'grouped'),(NULL,'ungrouped')) s(g,r)`)
	require.NoError(t, repo.UpsertHourlyMetrics(ctx, end, end.Add(time.Hour)))
	var successes, tokens int64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT success_count,token_consumed FROM ops_metrics_hourly WHERE bucket_start=$1 AND platform='openai' AND group_id IS NULL`, end).Scan(&successes, &tokens))
	require.EqualValues(t, 2, successes)
	require.EqualValues(t, 24, tokens)
	f.StartTime, f.EndTime, f.Platform = end, end.Add(time.Hour), "openai"
	for _, mode := range []service.OpsQueryMode{service.OpsQueryModeRaw, service.OpsQueryModePreagg} {
		f.QueryMode = mode
		o, err := repo.GetDashboardOverview(ctx, f)
		require.NoError(t, err)
		require.EqualValues(t, 2, o.SuccessCount)
		require.EqualValues(t, 24, o.TokenConsumed)
	}
}
