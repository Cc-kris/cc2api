// Package opsmetric supplies shared SQL for live and pre-aggregated ops metrics.
// Alias arguments are static SQL identifiers, never user input.
package opsmetric

import "strings"

func column(alias, name string) string {
	alias = strings.TrimSpace(alias)
	if alias == "" {
		return name
	}
	return alias + "." + name
}

func EffectiveStatus(alias string) string {
	return "COALESCE(NULLIF(" + column(alias, "upstream_status_code") + ", 0), " + column(alias, "status_code") + ", 0)"
}

func Failed(alias string) string {
	return EffectiveStatus(alias) + " >= 400"
}

func UpstreamLimited(alias string) string {
	effectiveStatus := EffectiveStatus(alias)
	textExpr := "LOWER(COALESCE(" + column(alias, "error_message") + ",'') || ' ' || COALESCE(" + column(alias, "upstream_error_message") + ",'') || ' ' || COALESCE(" + column(alias, "upstream_error_detail") + ",''))"
	return column(alias, "error_owner") + " = 'provider' AND NOT COALESCE(" + column(alias, "is_business_limited") + ",false) AND (" + effectiveStatus + " = 429 OR (" + effectiveStatus + " < 500 AND (" + textExpr + " LIKE '%insufficient balance%' OR " + textExpr + " LIKE '%quota%' OR " + textExpr + " LIKE '%usage limit%' OR " + textExpr + " LIKE '%subscription%' OR " + textExpr + " LIKE '%额度%' OR " + textExpr + " LIKE '%余额%')))"
}

func UpstreamError(alias string) string {
	return column(alias, "error_owner") + " = 'provider' AND NOT COALESCE(" + column(alias, "is_business_limited") + ",false) AND NOT (" + UpstreamLimited(alias) + ")"
}

func PlatformError(alias string) string {
	return column(alias, "error_owner") + " = 'platform' AND NOT COALESCE(" + column(alias, "is_business_limited") + ",false)"
}

func SLAError(alias string) string {
	return Failed(alias) + " AND (" + PlatformError(alias) + " OR " + UpstreamError(alias) + ")"
}

// UsageSuccess matches resolveUsageBillingRequestID. Keep the usage row for
// token sums even when a recovered attempt or a partial stream wins as a failure.
// The middleware UUID is independent of billing and upstream IDs, even across
// bucket boundaries. Legacy rows only have their billing ID; limit that fallback
// to a short interval and never infer a match for an empty ID.
func UsageSuccess() string {
	return `NOT EXISTS (
 SELECT 1 FROM ops_error_logs oe
 WHERE oe.api_key_id = ul.api_key_id AND oe.is_count_tokens = FALSE
 AND ` + Failed("oe") + `
 AND (oe.client_request_id = NULLIF(ul.ops_request_id, '') OR
  (ul.ops_request_id IS NULL AND NULLIF(ul.request_id, '') IS NOT NULL
   AND oe.created_at BETWEEN ul.created_at - INTERVAL '5 minutes' AND ul.created_at + INTERVAL '5 minutes'
   AND (oe.request_id = ul.request_id
     OR (ul.request_id LIKE 'client:_%' AND oe.client_request_id = substr(ul.request_id, 8))
     OR (ul.request_id LIKE 'local:_%' AND oe.request_id = substr(ul.request_id, 7)))))
 )`
}

// ErrorCounts keeps the dashboard and periodic collector on identical columns.
func ErrorCounts() string {
	status := EffectiveStatus("")
	provider := "error_owner = 'provider' AND NOT is_business_limited AND "
	return `COUNT(*) FILTER (WHERE ` + Failed("") + `) AS error_total,
 COUNT(*) FILTER (WHERE ` + Failed("") + ` AND is_business_limited) AS business_limited,
 COUNT(*) FILTER (WHERE ` + SLAError("") + `) AS error_sla,
 COUNT(*) FILTER (WHERE ` + provider + Failed("") + ` AND ` + status + ` NOT IN (429, 529)) AS upstream_excl,
 COUNT(*) FILTER (WHERE ` + provider + status + ` = 429) AS upstream_429,
 COUNT(*) FILTER (WHERE ` + provider + status + ` = 529) AS upstream_529`
}
